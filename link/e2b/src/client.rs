use std::collections::BTreeMap;
use std::time::Duration;

use base64::engine::general_purpose::STANDARD as BASE64;
use base64::Engine;
use bytes::{Buf, BytesMut};
use futures_util::StreamExt;
use reqwest::header::{HeaderMap, HeaderName, HeaderValue, AUTHORIZATION, CONTENT_TYPE};
use serde::{Deserialize, Serialize};
use url::Url;

use crate::config::{E2bEndpoints, E2bProcessSpec, E2bSandboxSpec};
use crate::E2bError;

const CONNECT_PROTOCOL_HEADER: &str = "connect-protocol-version";
const CONNECT_ACCEPT_ENCODING_HEADER: &str = "connect-accept-encoding";
const KEEPALIVE_PING_HEADER: &str = "keepalive-ping-interval";
const API_KEY_HEADER: &str = "x-api-key";
const ACCESS_TOKEN_HEADER: &str = "x-access-token";
const SANDBOX_ID_HEADER: &str = "e2b-sandbox-id";
const SANDBOX_PORT_HEADER: &str = "e2b-sandbox-port";
const DEFAULT_LEGACY_USER: &str = "user";
const CONNECT_HEADER_LEN: usize = 5;
const CONNECT_FLAG_MESSAGE: u8 = 0x00;
const CONNECT_FLAG_END_STREAM: u8 = 0x02;
const DEFAULT_MAX_CONNECT_FRAME: usize = 32 * 1024 * 1024;
const KILL_PROCESS_TIMEOUT: Duration = Duration::from_secs(5);

#[derive(Clone)]
pub struct E2bClient {
    http: reqwest::Client,
    endpoints: E2bEndpoints,
    api_key: String,
    request_timeout: Duration,
}

impl std::fmt::Debug for E2bClient {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("E2bClient")
            .field("endpoints", &self.endpoints)
            .field("api_key", &"<redacted>")
            .field("request_timeout", &self.request_timeout)
            .finish()
    }
}

#[derive(Clone)]
pub struct SandboxInstance {
    pub sandbox_id: String,
    pub template_id: Option<String>,
    pub envd_version: String,
    pub envd_access_token: Option<String>,
    pub domain: Option<String>,
    pub envd_url: Url,
    pub envd_port: u16,
}

impl std::fmt::Debug for SandboxInstance {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("SandboxInstance")
            .field("sandbox_id", &self.sandbox_id)
            .field("template_id", &self.template_id)
            .field("envd_version", &self.envd_version)
            .field(
                "envd_access_token",
                &self.envd_access_token.as_ref().map(|_| "<redacted>"),
            )
            .field("domain", &self.domain)
            .field("envd_url", &self.envd_url.as_str())
            .field("envd_port", &self.envd_port)
            .finish()
    }
}

impl SandboxInstance {
    pub fn supports_close_stdin(&self) -> bool {
        version_at_least(&self.envd_version, (0, 5, 2))
    }

    pub fn supports_octet_stream_upload(&self) -> bool {
        version_at_least(&self.envd_version, (0, 5, 7))
    }

    fn effective_user<'a>(&self, requested: Option<&'a str>) -> Option<&'a str> {
        match requested {
            Some(user) if !user.is_empty() => Some(user),
            _ if !version_at_least(&self.envd_version, (0, 4, 0)) => Some(DEFAULT_LEGACY_USER),
            _ => None,
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct CommandOutput {
    pub pid: u32,
    pub exit_code: i32,
    pub stdout: Vec<u8>,
    pub stderr: Vec<u8>,
    pub status: String,
    pub error: Option<String>,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum ProcessEvent {
    Start {
        pid: u32,
    },
    Stdout(Vec<u8>),
    Stderr(Vec<u8>),
    Keepalive,
    End {
        exit_code: i32,
        exited: bool,
        status: String,
        error: Option<String>,
    },
}

pub struct ProcessStream {
    pid: u32,
    reader: ConnectFrameReader,
}

impl ProcessStream {
    pub fn pid(&self) -> u32 {
        self.pid
    }

    pub async fn next_event(&mut self) -> Result<Option<ProcessEvent>, E2bError> {
        loop {
            let Some(frame) = self.reader.next_frame().await? else {
                return Ok(None);
            };
            match frame {
                ConnectFrame::Message(payload) => {
                    let wire: StartResponseWire =
                        serde_json::from_slice(&payload).map_err(|e| {
                            E2bError::Protocol(format!("invalid process event JSON: {e}"))
                        })?;
                    if let Some(event) = wire.into_event()? {
                        return Ok(Some(event));
                    }
                }
                ConnectFrame::EndStream(payload) => {
                    let end: ConnectEndStream = serde_json::from_slice(&payload).map_err(|e| {
                        E2bError::Protocol(format!("invalid Connect end-stream JSON: {e}"))
                    })?;
                    if let Some(error) = end.error {
                        return Err(map_connect_rpc_error(&error.code, error.message));
                    }
                    return Ok(None);
                }
            }
        }
    }
}

impl E2bClient {
    pub fn new(
        endpoints: E2bEndpoints,
        api_key: impl Into<String>,
        request_timeout: Duration,
    ) -> Result<Self, E2bError> {
        endpoints.validate()?;
        let api_key = api_key.into();
        if api_key.trim().is_empty() {
            return Err(E2bError::InvalidConfig("api_key must not be empty".into()));
        }
        let http = reqwest::Client::builder()
            .connect_timeout(Duration::from_secs(30))
            .build()
            .map_err(|error| {
                E2bError::Transport(format!("failed to build HTTP client: {error}"))
            })?;
        Ok(Self {
            http,
            endpoints,
            api_key,
            request_timeout,
        })
    }

    pub async fn create_sandbox(&self, spec: &E2bSandboxSpec) -> Result<SandboxInstance, E2bError> {
        self.create_sandbox_with_cleanup(spec, false, Duration::ZERO)
            .await
    }

    pub(crate) async fn create_sandbox_with_cleanup(
        &self,
        spec: &E2bSandboxSpec,
        kill_on_error: bool,
        kill_timeout: Duration,
    ) -> Result<SandboxInstance, E2bError> {
        spec.validate()?;
        let url = join_path(&self.endpoints.api_url, "sandboxes");
        let body = CreateSandboxRequest {
            template_id: &spec.template,
            timeout: duration_secs_ceil(spec.timeout),
            secure: spec.secure,
            allow_internet_access: spec.allow_internet_access,
            auto_pause: false,
            auto_resume: AutoResumeRequest { enabled: false },
            env_vars: &spec.env_vars,
            metadata: &spec.metadata,
        };
        let response = self
            .http
            .post(url)
            .timeout(self.request_timeout)
            .header(API_KEY_HEADER, &self.api_key)
            .json(&body)
            .send()
            .await
            .map_err(map_reqwest_error)?;
        let response = check_control_response(response, "sandbox").await?;
        let created: SandboxInfoResponse = response.json().await.map_err(|error| {
            E2bError::Protocol(format!("invalid create sandbox response: {error}"))
        })?;
        let sandbox_id = created.sandbox_id.clone();
        match self.build_instance(created) {
            Ok(instance) => Ok(instance),
            Err(error) => {
                if kill_on_error {
                    let _ =
                        tokio::time::timeout(kill_timeout, self.kill_sandbox(&sandbox_id)).await;
                }
                Err(error)
            }
        }
    }

    pub async fn connect_sandbox(
        &self,
        sandbox_id: &str,
        timeout: Duration,
    ) -> Result<SandboxInstance, E2bError> {
        let url = join_path(
            &self.endpoints.api_url,
            &format!("sandboxes/{sandbox_id}/connect"),
        );
        let body = TimeoutRequest {
            timeout: duration_secs_ceil(timeout),
        };
        let response = self
            .http
            .post(url)
            .timeout(self.request_timeout)
            .header(API_KEY_HEADER, &self.api_key)
            .json(&body)
            .send()
            .await
            .map_err(map_reqwest_error)?;
        let response = check_control_response(response, sandbox_id).await?;
        let connected: SandboxInfoResponse = response.json().await.map_err(|error| {
            E2bError::Protocol(format!("invalid connect sandbox response: {error}"))
        })?;
        self.build_instance(connected)
    }

    pub async fn set_timeout(&self, sandbox_id: &str, timeout: Duration) -> Result<(), E2bError> {
        let url = join_path(
            &self.endpoints.api_url,
            &format!("sandboxes/{sandbox_id}/timeout"),
        );
        let body = TimeoutRequest {
            timeout: duration_secs_ceil(timeout),
        };
        let response = self
            .http
            .post(url)
            .timeout(self.request_timeout)
            .header(API_KEY_HEADER, &self.api_key)
            .json(&body)
            .send()
            .await
            .map_err(map_reqwest_error)?;
        let _ = check_control_response(response, sandbox_id).await?;
        Ok(())
    }

    pub async fn kill_sandbox(&self, sandbox_id: &str) -> Result<bool, E2bError> {
        let url = join_path(&self.endpoints.api_url, &format!("sandboxes/{sandbox_id}"));
        let response = self
            .http
            .delete(url)
            .timeout(self.request_timeout)
            .header(API_KEY_HEADER, &self.api_key)
            .send()
            .await
            .map_err(map_reqwest_error)?;
        if response.status() == reqwest::StatusCode::NOT_FOUND {
            return Ok(false);
        }
        let _ = check_control_response(response, sandbox_id).await?;
        Ok(true)
    }

    pub async fn health(&self, sandbox: &SandboxInstance) -> Result<bool, E2bError> {
        let url = join_path(&sandbox.envd_url, "health");
        let headers = envd_headers(sandbox, None)?;
        let response = self
            .http
            .get(url)
            .timeout(self.request_timeout)
            .headers(headers)
            .send()
            .await
            .map_err(map_reqwest_error)?;
        if response.status() == reqwest::StatusCode::BAD_GATEWAY {
            return Ok(false);
        }
        let _ = check_envd_response(response, "health").await?;
        Ok(true)
    }

    pub async fn upload_file(
        &self,
        sandbox: &SandboxInstance,
        remote_path: &str,
        bytes: &[u8],
        user: Option<&str>,
    ) -> Result<(), E2bError> {
        let mut url = join_path(&sandbox.envd_url, "files");
        let effective_user = sandbox.effective_user(user);
        {
            let mut query = url.query_pairs_mut();
            query.append_pair("path", remote_path);
            if let Some(username) = effective_user {
                query.append_pair("username", username);
            }
        }
        let mut headers = envd_headers(sandbox, effective_user)?;
        let body = if sandbox.supports_octet_stream_upload() {
            headers.insert(
                CONTENT_TYPE,
                HeaderValue::from_static("application/octet-stream"),
            );
            bytes.to_vec()
        } else {
            let boundary = "----rutis-link-e2b-upload-7f3a9c2e";
            let content_type = format!("multipart/form-data; boundary={boundary}");
            headers.insert(
                CONTENT_TYPE,
                HeaderValue::from_str(&content_type).map_err(|error| {
                    E2bError::InvalidConfig(format!("invalid multipart header: {error}"))
                })?,
            );
            build_multipart_file_body(boundary, remote_path, bytes)
        };
        let response = self
            .http
            .post(url)
            .timeout(self.request_timeout)
            .headers(headers)
            .body(body)
            .send()
            .await
            .map_err(map_reqwest_error)?;
        let _ = check_envd_response(response, remote_path).await?;
        Ok(())
    }

    pub async fn start_process(
        &self,
        sandbox: &SandboxInstance,
        spec: &E2bProcessSpec,
        stdin: bool,
        keepalive_interval_secs: u64,
        start_timeout: Duration,
        max_frame_bytes: usize,
    ) -> Result<ProcessStream, E2bError> {
        spec.validate()?;
        let url = join_path(&sandbox.envd_url, "process.Process/Start");
        let effective_user = sandbox.effective_user(spec.user.as_deref());
        let mut headers = envd_headers(sandbox, effective_user)?;
        headers.insert(
            CONTENT_TYPE,
            HeaderValue::from_static("application/connect+json"),
        );
        headers.insert(
            HeaderName::from_static(CONNECT_PROTOCOL_HEADER),
            HeaderValue::from_static("1"),
        );
        headers.insert(
            HeaderName::from_static(CONNECT_ACCEPT_ENCODING_HEADER),
            HeaderValue::from_static("identity"),
        );
        if keepalive_interval_secs > 0 {
            headers.insert(
                HeaderName::from_static(KEEPALIVE_PING_HEADER),
                HeaderValue::from_str(&keepalive_interval_secs.to_string()).map_err(|error| {
                    E2bError::InvalidConfig(format!("invalid keepalive interval: {error}"))
                })?,
            );
        }
        let payload = serde_json::to_vec(&StartRequestWire {
            process: ProcessConfigWire {
                cmd: &spec.cmd,
                args: &spec.args,
                envs: &spec.env_vars,
                cwd: spec.cwd.as_deref(),
            },
            stdin,
        })
        .map_err(|error| E2bError::Protocol(format!("failed to encode StartRequest: {error}")))?;
        let framed = encode_connect_frame(CONNECT_FLAG_MESSAGE, &payload)?;

        let deadline = tokio::time::Instant::now()
            .checked_add(start_timeout)
            .ok_or_else(|| {
                E2bError::InvalidConfig("start_timeout exceeds representable time".into())
            })?;
        let http = &self.http;
        let (first_frame, reader) = tokio::time::timeout_at(deadline, async move {
            let response = http
                .post(url)
                .headers(headers)
                .body(framed)
                .send()
                .await
                .map_err(map_reqwest_error)?;
            let response = check_envd_response(response, "process.Process/Start").await?;
            let mut reader = ConnectFrameReader::new(
                response.bytes_stream(),
                max_frame_bytes.max(DEFAULT_MAX_CONNECT_FRAME),
            );
            let first_frame = reader.next_frame().await?;
            Ok::<_, E2bError>((first_frame, reader))
        })
        .await
        .map_err(|_| E2bError::Timeout("timed out starting remote sandbox process".into()))??;
        let Some(frame) = first_frame else {
            return Err(E2bError::Protocol(
                "process stream ended before start event".into(),
            ));
        };
        match frame {
            ConnectFrame::Message(payload) => {
                let wire: StartResponseWire =
                    serde_json::from_slice(&payload).map_err(|error| {
                        E2bError::Protocol(format!("invalid start event JSON: {error}"))
                    })?;
                match wire.into_event()? {
                    Some(ProcessEvent::Start { pid }) => Ok(ProcessStream { pid, reader }),
                    Some(ProcessEvent::End {
                        exit_code,
                        status,
                        error,
                        ..
                    }) => Err(E2bError::ProcessExited {
                        exit_code,
                        status,
                        error,
                    }),
                    other => Err(E2bError::Protocol(format!(
                        "expected start event, received {other:?}"
                    ))),
                }
            }
            ConnectFrame::EndStream(payload) => {
                let end: ConnectEndStream = serde_json::from_slice(&payload).map_err(|error| {
                    E2bError::Protocol(format!("invalid Connect end-stream JSON: {error}"))
                })?;
                if let Some(error) = end.error {
                    Err(map_connect_rpc_error(&error.code, error.message))
                } else {
                    Err(E2bError::Protocol(
                        "process stream closed cleanly before start event".into(),
                    ))
                }
            }
        }
    }

    pub async fn run_command(
        &self,
        sandbox: &SandboxInstance,
        spec: &E2bProcessSpec,
        timeout: Duration,
    ) -> Result<CommandOutput, E2bError> {
        let mut stream = self
            .start_process(sandbox, spec, false, 50, timeout, DEFAULT_MAX_CONNECT_FRAME)
            .await?;
        let pid = stream.pid();
        let mut stdout = Vec::new();
        let mut stderr = Vec::new();
        let deadline = tokio::time::Instant::now()
            .checked_add(timeout)
            .ok_or_else(|| {
                E2bError::InvalidConfig("command timeout exceeds representable time".into())
            })?;
        loop {
            let remaining = deadline.saturating_duration_since(tokio::time::Instant::now());
            let event = if remaining.is_zero() {
                None
            } else {
                match tokio::time::timeout(remaining, stream.next_event()).await {
                    Ok(result) => Some(result?),
                    Err(_) => None,
                }
            };
            let Some(event) = event else {
                let _ = tokio::time::timeout(KILL_PROCESS_TIMEOUT, self.kill_process(sandbox, pid))
                    .await;
                return Err(E2bError::Timeout("remote command timed out".into()));
            };
            match event {
                Some(ProcessEvent::Stdout(chunk)) => stdout.extend_from_slice(&chunk),
                Some(ProcessEvent::Stderr(chunk)) => stderr.extend_from_slice(&chunk),
                Some(ProcessEvent::Keepalive | ProcessEvent::Start { .. }) => {}
                Some(ProcessEvent::End {
                    exit_code,
                    status,
                    error,
                    ..
                }) => {
                    return Ok(CommandOutput {
                        pid,
                        exit_code,
                        stdout,
                        stderr,
                        status,
                        error,
                    });
                }
                None => {
                    return Err(E2bError::Protocol(
                        "process stream ended without an end event".into(),
                    ));
                }
            }
        }
    }

    pub async fn send_stdin(
        &self,
        sandbox: &SandboxInstance,
        pid: u32,
        data: &[u8],
    ) -> Result<(), E2bError> {
        let url = join_path(&sandbox.envd_url, "process.Process/SendInput");
        let headers = connect_unary_headers(sandbox)?;
        let body = SendInputRequestWire {
            process: ProcessSelectorWire { pid },
            input: ProcessInputWire {
                stdin: BASE64.encode(data),
            },
        };
        let response = self
            .http
            .post(url)
            .timeout(self.request_timeout)
            .headers(headers)
            .json(&body)
            .send()
            .await
            .map_err(map_reqwest_error)?;
        let _ = check_envd_response(response, "process.Process/SendInput").await?;
        Ok(())
    }

    pub async fn close_stdin(&self, sandbox: &SandboxInstance, pid: u32) -> Result<(), E2bError> {
        let url = join_path(&sandbox.envd_url, "process.Process/CloseStdin");
        let headers = connect_unary_headers(sandbox)?;
        let body = CloseStdinRequestWire {
            process: ProcessSelectorWire { pid },
        };
        let response = self
            .http
            .post(url)
            .timeout(self.request_timeout)
            .headers(headers)
            .json(&body)
            .send()
            .await
            .map_err(map_reqwest_error)?;
        let _ = check_envd_response(response, "process.Process/CloseStdin").await?;
        Ok(())
    }

    pub async fn kill_process(
        &self,
        sandbox: &SandboxInstance,
        pid: u32,
    ) -> Result<bool, E2bError> {
        let url = join_path(&sandbox.envd_url, "process.Process/SendSignal");
        let headers = connect_unary_headers(sandbox)?;
        let body = SendSignalRequestWire {
            process: ProcessSelectorWire { pid },
            signal: "SIGNAL_SIGKILL",
        };
        let response = self
            .http
            .post(url)
            .timeout(self.request_timeout)
            .headers(headers)
            .json(&body)
            .send()
            .await
            .map_err(map_reqwest_error)?;
        if response.status() == reqwest::StatusCode::NOT_FOUND {
            return Ok(false);
        }
        match check_envd_response(response, "process.Process/SendSignal").await {
            Ok(_) => Ok(true),
            Err(E2bError::NotFound { .. }) => Ok(false),
            Err(error) => Err(error),
        }
    }

    fn build_instance(&self, info: SandboxInfoResponse) -> Result<SandboxInstance, E2bError> {
        let envd_url = self
            .endpoints
            .resolve_envd_url(&info.sandbox_id, info.domain.as_deref())?;
        Ok(SandboxInstance {
            sandbox_id: info.sandbox_id,
            template_id: info.template_id,
            envd_version: info.envd_version.unwrap_or_else(|| "0.1.0".into()),
            envd_access_token: info.envd_access_token.filter(|token| !token.is_empty()),
            domain: info.domain.filter(|domain| !domain.is_empty()),
            envd_url,
            envd_port: self.endpoints.envd_port,
        })
    }
}

enum ConnectFrame {
    Message(Vec<u8>),
    EndStream(Vec<u8>),
}

struct ConnectFrameReader {
    stream: std::pin::Pin<
        Box<dyn futures_util::Stream<Item = Result<bytes::Bytes, reqwest::Error>> + Send>,
    >,
    buffer: BytesMut,
    max_frame_bytes: usize,
    eof: bool,
}

impl ConnectFrameReader {
    fn new(
        stream: impl futures_util::Stream<Item = Result<bytes::Bytes, reqwest::Error>> + Send + 'static,
        max_frame_bytes: usize,
    ) -> Self {
        Self {
            stream: Box::pin(stream),
            buffer: BytesMut::new(),
            max_frame_bytes,
            eof: false,
        }
    }

    async fn next_frame(&mut self) -> Result<Option<ConnectFrame>, E2bError> {
        loop {
            if self.buffer.len() >= CONNECT_HEADER_LEN {
                let flags = self.buffer[0];
                let len = u32::from_be_bytes([
                    self.buffer[1],
                    self.buffer[2],
                    self.buffer[3],
                    self.buffer[4],
                ]) as usize;
                if len > self.max_frame_bytes {
                    return Err(E2bError::Protocol(format!(
                        "Connect frame length {len} exceeds maximum {}",
                        self.max_frame_bytes
                    )));
                }
                if self.buffer.len() >= CONNECT_HEADER_LEN + len {
                    self.buffer.advance(CONNECT_HEADER_LEN);
                    let payload = self.buffer.split_to(len).to_vec();
                    return match flags {
                        CONNECT_FLAG_MESSAGE => Ok(Some(ConnectFrame::Message(payload))),
                        CONNECT_FLAG_END_STREAM => Ok(Some(ConnectFrame::EndStream(payload))),
                        other => Err(E2bError::Protocol(format!(
                            "unsupported Connect frame flags 0x{other:02x}"
                        ))),
                    };
                }
            }
            if self.eof {
                if self.buffer.is_empty() {
                    return Ok(None);
                }
                return Err(E2bError::Protocol(
                    "Connect stream ended inside a frame".into(),
                ));
            }
            match self.stream.next().await {
                Some(Ok(chunk)) => self.buffer.extend_from_slice(&chunk),
                Some(Err(error)) => return Err(map_reqwest_error(error)),
                None => self.eof = true,
            }
        }
    }
}

pub(crate) fn encode_connect_frame(flags: u8, payload: &[u8]) -> Result<Vec<u8>, E2bError> {
    let len = u32::try_from(payload.len())
        .map_err(|_| E2bError::Protocol("Connect request frame exceeds u32 length".into()))?;
    let mut out = Vec::with_capacity(CONNECT_HEADER_LEN + payload.len());
    out.push(flags);
    out.extend_from_slice(&len.to_be_bytes());
    out.extend_from_slice(payload);
    Ok(out)
}

fn connect_unary_headers(sandbox: &SandboxInstance) -> Result<HeaderMap, E2bError> {
    let mut headers = envd_headers(sandbox, None)?;
    headers.insert(CONTENT_TYPE, HeaderValue::from_static("application/json"));
    headers.insert(
        HeaderName::from_static(CONNECT_PROTOCOL_HEADER),
        HeaderValue::from_static("1"),
    );
    Ok(headers)
}

fn envd_headers(sandbox: &SandboxInstance, user: Option<&str>) -> Result<HeaderMap, E2bError> {
    let mut headers = HeaderMap::new();
    headers.insert(
        HeaderName::from_static(SANDBOX_ID_HEADER),
        HeaderValue::from_str(&sandbox.sandbox_id)
            .map_err(|error| E2bError::Protocol(format!("invalid sandbox_id header: {error}")))?,
    );
    headers.insert(
        HeaderName::from_static(SANDBOX_PORT_HEADER),
        HeaderValue::from_str(&sandbox.envd_port.to_string())
            .map_err(|error| E2bError::Protocol(format!("invalid envd_port header: {error}")))?,
    );
    if let Some(token) = &sandbox.envd_access_token {
        headers.insert(
            HeaderName::from_static(ACCESS_TOKEN_HEADER),
            HeaderValue::from_str(token).map_err(|error| {
                E2bError::Protocol(format!("invalid envd_access_token header: {error}"))
            })?,
        );
    }
    if let Some(username) = user {
        let encoded = BASE64.encode(format!("{username}:"));
        headers.insert(
            AUTHORIZATION,
            HeaderValue::from_str(&format!("Basic {encoded}")).map_err(|error| {
                E2bError::InvalidConfig(format!("invalid basic auth username: {error}"))
            })?,
        );
    }
    Ok(headers)
}

fn join_path(base: &Url, suffix: &str) -> Url {
    let mut url = base.clone();
    let existing = url.path().trim_end_matches('/');
    let suffix = suffix.trim_start_matches('/');
    if existing.is_empty() {
        url.set_path(&format!("/{suffix}"));
    } else {
        url.set_path(&format!("{existing}/{suffix}"));
    }
    url
}

fn duration_secs_ceil(duration: Duration) -> u64 {
    let secs = duration.as_secs();
    if duration.subsec_nanos() > 0 {
        secs.saturating_add(1)
    } else {
        secs.max(1)
    }
}

fn build_multipart_file_body(boundary: &str, filename: &str, bytes: &[u8]) -> Vec<u8> {
    let escaped_name = filename.replace('"', "_");
    let header = format!(
        "--{boundary}\r\nContent-Disposition: form-data; name=\"file\"; filename=\"{escaped_name}\"\r\nContent-Type: application/octet-stream\r\n\r\n"
    );
    let footer = format!("\r\n--{boundary}--\r\n");
    let mut out = Vec::with_capacity(header.len() + bytes.len() + footer.len());
    out.extend_from_slice(header.as_bytes());
    out.extend_from_slice(bytes);
    out.extend_from_slice(footer.as_bytes());
    out
}

fn version_at_least(version: &str, target: (u64, u64, u64)) -> bool {
    let mut parts = version
        .trim_start_matches('v')
        .split(['.', '-', '+'])
        .map(|part| part.parse::<u64>().unwrap_or(0));
    let parsed = (
        parts.next().unwrap_or(0),
        parts.next().unwrap_or(0),
        parts.next().unwrap_or(0),
    );
    parsed >= target
}

fn map_reqwest_error(error: reqwest::Error) -> E2bError {
    if error.is_timeout() {
        E2bError::Timeout(error.to_string())
    } else {
        E2bError::Transport(error.to_string())
    }
}

async fn check_control_response(
    response: reqwest::Response,
    resource: &str,
) -> Result<reqwest::Response, E2bError> {
    let status = response.status();
    if status.is_success() {
        return Ok(response);
    }
    let detail = extract_error_detail(response).await;
    Err(match status.as_u16() {
        401 | 403 => E2bError::AuthRejected {
            status: status.as_u16(),
            detail,
        },
        404 => E2bError::NotFound {
            resource: resource.to_owned(),
            detail,
        },
        429 => E2bError::RateLimited { detail },
        code => E2bError::Http {
            status: code,
            detail,
        },
    })
}

async fn check_envd_response(
    response: reqwest::Response,
    resource: &str,
) -> Result<reqwest::Response, E2bError> {
    let status = response.status();
    if status.is_success() {
        return Ok(response);
    }
    let body = response.text().await.unwrap_or_default();
    if let Ok(connect_err) = serde_json::from_str::<ConnectErrorWire>(&body) {
        if !connect_err.code.is_empty() {
            return Err(map_connect_rpc_error(
                &connect_err.code,
                connect_err.message,
            ));
        }
    }
    let detail = extract_message_from_body(&body).unwrap_or_else(|| {
        status
            .canonical_reason()
            .unwrap_or("request failed")
            .to_owned()
    });
    Err(match status.as_u16() {
        401 | 403 => E2bError::AuthRejected {
            status: status.as_u16(),
            detail,
        },
        404 => E2bError::NotFound {
            resource: resource.to_owned(),
            detail,
        },
        429 => E2bError::RateLimited { detail },
        code => E2bError::Http {
            status: code,
            detail,
        },
    })
}

async fn extract_error_detail(response: reqwest::Response) -> String {
    let reason = response
        .status()
        .canonical_reason()
        .unwrap_or("request failed")
        .to_owned();
    let body = response.text().await.unwrap_or_default();
    extract_message_from_body(&body).unwrap_or(reason)
}

fn extract_message_from_body(body: &str) -> Option<String> {
    let trimmed = body.trim();
    if trimmed.is_empty() {
        return None;
    }
    if let Ok(json) = serde_json::from_str::<serde_json::Value>(trimmed) {
        if let Some(message) = json.get("message").and_then(|value| value.as_str()) {
            if !message.is_empty() {
                return Some(message.to_owned());
            }
        }
        if let Some(error) = json.get("error").and_then(|value| value.as_str()) {
            if !error.is_empty() {
                return Some(error.to_owned());
            }
        }
    }
    Some(trimmed.chars().take(512).collect())
}

fn map_connect_rpc_error(code: &str, message: Option<String>) -> E2bError {
    let detail = message.unwrap_or_else(|| code.to_owned());
    match code {
        "unauthenticated" | "permission_denied" => E2bError::AuthRejected {
            status: 401,
            detail,
        },
        "not_found" => E2bError::NotFound {
            resource: "process".into(),
            detail,
        },
        "resource_exhausted" => E2bError::RateLimited { detail },
        "deadline_exceeded" | "canceled" => E2bError::Timeout(detail),
        "unavailable" => E2bError::Transport(detail),
        _ => E2bError::Protocol(format!("{code}: {detail}")),
    }
}

#[derive(Serialize)]
struct CreateSandboxRequest<'a> {
    #[serde(rename = "templateID")]
    template_id: &'a str,
    timeout: u64,
    secure: bool,
    allow_internet_access: bool,
    #[serde(rename = "autoPause")]
    auto_pause: bool,
    #[serde(rename = "autoResume")]
    auto_resume: AutoResumeRequest,
    #[serde(rename = "envVars", skip_serializing_if = "BTreeMap::is_empty")]
    env_vars: &'a BTreeMap<String, String>,
    #[serde(skip_serializing_if = "BTreeMap::is_empty")]
    metadata: &'a BTreeMap<String, String>,
}

#[derive(Serialize)]
struct AutoResumeRequest {
    enabled: bool,
}

#[derive(Serialize)]
struct TimeoutRequest {
    timeout: u64,
}

#[derive(Deserialize)]
struct SandboxInfoResponse {
    #[serde(rename = "sandboxID")]
    sandbox_id: String,
    #[serde(rename = "templateID", default)]
    template_id: Option<String>,
    #[serde(rename = "envdVersion", default)]
    envd_version: Option<String>,
    #[serde(rename = "envdAccessToken", default)]
    envd_access_token: Option<String>,
    #[serde(default)]
    domain: Option<String>,
}

#[derive(Serialize)]
struct StartRequestWire<'a> {
    process: ProcessConfigWire<'a>,
    stdin: bool,
}

fn slice_is_empty<T>(slice: &[T]) -> bool {
    slice.is_empty()
}

#[derive(Serialize)]
struct ProcessConfigWire<'a> {
    cmd: &'a str,
    #[serde(skip_serializing_if = "slice_is_empty")]
    args: &'a [String],
    #[serde(skip_serializing_if = "BTreeMap::is_empty")]
    envs: &'a BTreeMap<String, String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    cwd: Option<&'a str>,
}

#[derive(Serialize)]
struct ProcessSelectorWire {
    pid: u32,
}

#[derive(Serialize)]
struct SendInputRequestWire {
    process: ProcessSelectorWire,
    input: ProcessInputWire,
}

#[derive(Serialize)]
struct ProcessInputWire {
    stdin: String,
}

#[derive(Serialize)]
struct CloseStdinRequestWire {
    process: ProcessSelectorWire,
}

#[derive(Serialize)]
struct SendSignalRequestWire<'a> {
    process: ProcessSelectorWire,
    signal: &'a str,
}

#[derive(Deserialize)]
struct StartResponseWire {
    #[serde(default)]
    event: Option<ProcessEventWire>,
}

#[derive(Deserialize)]
struct ProcessEventWire {
    #[serde(default)]
    start: Option<StartEventWire>,
    #[serde(default)]
    data: Option<DataEventWire>,
    #[serde(default)]
    end: Option<EndEventWire>,
    #[serde(default)]
    keepalive: Option<serde_json::Value>,
}

#[derive(Deserialize)]
struct StartEventWire {
    pid: u32,
}

#[derive(Deserialize)]
struct DataEventWire {
    #[serde(default)]
    stdout: Option<String>,
    #[serde(default)]
    stderr: Option<String>,
}

#[derive(Deserialize)]
struct EndEventWire {
    #[serde(rename = "exitCode", alias = "exit_code", default)]
    exit_code: i32,
    #[serde(default)]
    exited: bool,
    #[serde(default)]
    status: String,
    #[serde(default)]
    error: Option<String>,
}

#[derive(Deserialize)]
struct ConnectEndStream {
    #[serde(default)]
    error: Option<ConnectErrorWire>,
}

#[derive(Deserialize)]
struct ConnectErrorWire {
    #[serde(default)]
    code: String,
    #[serde(default)]
    message: Option<String>,
}

impl StartResponseWire {
    fn into_event(self) -> Result<Option<ProcessEvent>, E2bError> {
        let Some(event) = self.event else {
            return Ok(None);
        };
        if let Some(start) = event.start {
            return Ok(Some(ProcessEvent::Start { pid: start.pid }));
        }
        if let Some(data) = event.data {
            if let Some(stdout) = data.stdout {
                let decoded = BASE64.decode(stdout).map_err(|error| {
                    E2bError::Protocol(format!("invalid stdout base64: {error}"))
                })?;
                return Ok(Some(ProcessEvent::Stdout(decoded)));
            }
            if let Some(stderr) = data.stderr {
                let decoded = BASE64.decode(stderr).map_err(|error| {
                    E2bError::Protocol(format!("invalid stderr base64: {error}"))
                })?;
                return Ok(Some(ProcessEvent::Stderr(decoded)));
            }
            return Ok(None);
        }
        if let Some(end) = event.end {
            return Ok(Some(ProcessEvent::End {
                exit_code: end.exit_code,
                exited: end.exited,
                status: end.status,
                error: end.error,
            }));
        }
        if event.keepalive.is_some() {
            return Ok(Some(ProcessEvent::Keepalive));
        }
        Ok(None)
    }
}
