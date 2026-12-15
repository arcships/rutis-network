use std::collections::BTreeMap;
use std::fmt;
use std::sync::Arc;
use std::time::Duration;

use rutis_bridge::pipe::MAX_MESSAGE;
use url::Url;

use crate::E2bError;

pub const DEFAULT_TEMPLATE: &str = "base";
pub const DEFAULT_ENVD_PORT: u16 = 49983;
pub const DEFAULT_SANDBOX_TIMEOUT: Duration = Duration::from_secs(300);
pub const DEFAULT_RENEW_TIMEOUT: Duration = Duration::from_secs(600);
pub const DEFAULT_REQUEST_TIMEOUT: Duration = Duration::from_secs(60);
pub const DEFAULT_START_TIMEOUT: Duration = Duration::from_secs(60);
pub const DEFAULT_KEEPALIVE_INTERVAL_SECS: u64 = 50;
pub const DEFAULT_CHANNEL_BUFFER: usize = 64;
pub const DEFAULT_STDIN_CHUNK_BYTES: usize = 256 * 1024;
pub const DEFAULT_UPLOAD_CHUNK_BYTES: usize = 4 * 1024 * 1024;
pub const DEFAULT_OUTBOUND_LIMIT: usize = 16 * 1024 * 1024;

#[derive(Clone, PartialEq, Eq)]
pub struct E2bEndpoints {
    pub api_url: Url,
    pub sandbox_url: Option<Url>,
    pub domain: Option<String>,
    pub envd_port: u16,
}

impl fmt::Debug for E2bEndpoints {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("E2bEndpoints")
            .field("api_url", &self.api_url.as_str())
            .field("sandbox_url", &self.sandbox_url.as_ref().map(Url::as_str))
            .field("domain", &self.domain)
            .field("envd_port", &self.envd_port)
            .finish()
    }
}

impl E2bEndpoints {
    pub fn new(api_url: Url) -> Result<Self, E2bError> {
        validate_http_url(&api_url, "api_url")?;
        Ok(Self {
            api_url: strip_trailing_slash(api_url),
            sandbox_url: None,
            domain: None,
            envd_port: DEFAULT_ENVD_PORT,
        })
    }

    pub fn with_sandbox_url(mut self, sandbox_url: Url) -> Result<Self, E2bError> {
        validate_http_url(&sandbox_url, "sandbox_url")?;
        self.sandbox_url = Some(strip_trailing_slash(sandbox_url));
        Ok(self)
    }

    pub fn with_domain(mut self, domain: impl Into<String>) -> Self {
        self.domain = Some(domain.into());
        self
    }

    pub fn validate(&self) -> Result<(), E2bError> {
        validate_http_url(&self.api_url, "api_url")?;
        if let Some(sandbox_url) = &self.sandbox_url {
            validate_http_url(sandbox_url, "sandbox_url")?;
        }
        if self.envd_port == 0 {
            return Err(E2bError::InvalidConfig(
                "envd_port must be greater than zero".into(),
            ));
        }
        Ok(())
    }

    pub fn resolve_envd_url(
        &self,
        sandbox_id: &str,
        sandbox_domain: Option<&str>,
    ) -> Result<Url, E2bError> {
        if let Some(url) = &self.sandbox_url {
            return Ok(url.clone());
        }
        let domain = sandbox_domain
            .filter(|d| !d.trim().is_empty())
            .or_else(|| self.domain.as_deref().filter(|d| !d.trim().is_empty()))
            .ok_or_else(|| {
                E2bError::InvalidConfig(
                    "neither sandbox_url nor sandbox domain was provided".into(),
                )
            })?;
        let raw = format!("https://{}-{sandbox_id}.{domain}", self.envd_port);
        Url::parse(&raw)
            .map(strip_trailing_slash)
            .map_err(|error| E2bError::InvalidConfig(format!("invalid envd url {raw:?}: {error}")))
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct E2bSandboxSpec {
    pub template: String,
    pub timeout: Duration,
    pub renew_interval: Option<Duration>,
    pub renew_timeout: Duration,
    pub env_vars: BTreeMap<String, String>,
    pub metadata: BTreeMap<String, String>,
    pub allow_internet_access: bool,
    pub secure: bool,
}

impl Default for E2bSandboxSpec {
    fn default() -> Self {
        Self {
            template: DEFAULT_TEMPLATE.into(),
            timeout: DEFAULT_SANDBOX_TIMEOUT,
            renew_interval: None,
            renew_timeout: DEFAULT_RENEW_TIMEOUT,
            env_vars: BTreeMap::new(),
            metadata: BTreeMap::new(),
            allow_internet_access: true,
            secure: true,
        }
    }
}

impl E2bSandboxSpec {
    pub fn validate(&self) -> Result<(), E2bError> {
        if self.template.trim().is_empty() {
            return Err(E2bError::InvalidConfig("template must not be empty".into()));
        }
        if self.timeout < Duration::from_secs(1) {
            return Err(E2bError::InvalidConfig(
                "sandbox timeout must be at least 1 second".into(),
            ));
        }
        if let Some(interval) = self.renew_interval {
            if interval < Duration::from_secs(1) {
                return Err(E2bError::InvalidConfig(
                    "renew_interval must be at least 1 second".into(),
                ));
            }
            if interval >= self.timeout {
                return Err(E2bError::InvalidConfig(
                    "renew_interval must be less than sandbox timeout".into(),
                ));
            }
            if self.renew_timeout <= interval {
                return Err(E2bError::InvalidConfig(
                    "renew_timeout must be greater than renew_interval".into(),
                ));
            }
        }
        Ok(())
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct E2bProcessSpec {
    pub cmd: String,
    pub args: Vec<String>,
    pub cwd: Option<String>,
    pub env_vars: BTreeMap<String, String>,
    pub user: Option<String>,
}

impl E2bProcessSpec {
    pub fn new(cmd: impl Into<String>, args: impl IntoIterator<Item = impl Into<String>>) -> Self {
        Self {
            cmd: cmd.into(),
            args: args.into_iter().map(Into::into).collect(),
            cwd: None,
            env_vars: BTreeMap::new(),
            user: None,
        }
    }

    pub fn shell(command: impl Into<String>) -> Self {
        Self::new("/bin/sh", ["-c".to_owned(), command.into()])
    }

    pub fn validate(&self) -> Result<(), E2bError> {
        if self.cmd.trim().is_empty() {
            return Err(E2bError::InvalidConfig(
                "process cmd must not be empty".into(),
            ));
        }
        Ok(())
    }
}

#[derive(Clone)]
pub struct E2bFileUpload {
    pub remote_path: String,
    pub bytes: Arc<[u8]>,
    pub executable: bool,
}

impl fmt::Debug for E2bFileUpload {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("E2bFileUpload")
            .field("remote_path", &self.remote_path)
            .field("bytes_len", &self.bytes.len())
            .field("executable", &self.executable)
            .finish()
    }
}

impl E2bFileUpload {
    pub fn new(remote_path: impl Into<String>, bytes: impl Into<Arc<[u8]>>) -> Self {
        Self {
            remote_path: remote_path.into(),
            bytes: bytes.into(),
            executable: false,
        }
    }

    pub fn executable(mut self, executable: bool) -> Self {
        self.executable = executable;
        self
    }

    pub fn validate(&self) -> Result<(), E2bError> {
        if self.remote_path.trim().is_empty() {
            return Err(E2bError::InvalidConfig(
                "upload remote_path must not be empty".into(),
            ));
        }
        if self.remote_path.contains('\0') {
            return Err(E2bError::InvalidConfig(
                "upload remote_path must not contain NUL bytes".into(),
            ));
        }
        Ok(())
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct E2bLinkLimits {
    pub max_message: usize,
    pub channel_buffer: usize,
    pub stdin_chunk_bytes: usize,
    pub upload_chunk_bytes: usize,
    pub outbound_limit: Option<usize>,
    pub request_timeout: Duration,
    pub start_timeout: Duration,
    pub keepalive_interval_secs: u64,
}

impl Default for E2bLinkLimits {
    fn default() -> Self {
        Self {
            max_message: MAX_MESSAGE,
            channel_buffer: DEFAULT_CHANNEL_BUFFER,
            stdin_chunk_bytes: DEFAULT_STDIN_CHUNK_BYTES,
            upload_chunk_bytes: DEFAULT_UPLOAD_CHUNK_BYTES,
            outbound_limit: Some(DEFAULT_OUTBOUND_LIMIT),
            request_timeout: DEFAULT_REQUEST_TIMEOUT,
            start_timeout: DEFAULT_START_TIMEOUT,
            keepalive_interval_secs: DEFAULT_KEEPALIVE_INTERVAL_SECS,
        }
    }
}

impl E2bLinkLimits {
    pub fn validate(&self) -> Result<(), E2bError> {
        if self.max_message == 0 {
            return Err(E2bError::InvalidConfig(
                "max_message must be greater than zero".into(),
            ));
        }
        if self.channel_buffer == 0 {
            return Err(E2bError::InvalidConfig(
                "channel_buffer must be greater than zero".into(),
            ));
        }
        if self.stdin_chunk_bytes == 0 {
            return Err(E2bError::InvalidConfig(
                "stdin_chunk_bytes must be greater than zero".into(),
            ));
        }
        if self.upload_chunk_bytes == 0 {
            return Err(E2bError::InvalidConfig(
                "upload_chunk_bytes must be greater than zero".into(),
            ));
        }
        if self.request_timeout.is_zero() {
            return Err(E2bError::InvalidConfig(
                "request_timeout must be greater than zero".into(),
            ));
        }
        if self.start_timeout.is_zero() {
            return Err(E2bError::InvalidConfig(
                "start_timeout must be greater than zero".into(),
            ));
        }
        Ok(())
    }
}

pub type StderrSink = Arc<dyn Fn(&[u8]) + Send + Sync>;

#[derive(Clone)]
pub struct E2bLinkConfig {
    pub endpoints: E2bEndpoints,
    pub api_key: String,
    pub sandbox: E2bSandboxSpec,
    pub process: E2bProcessSpec,
    pub uploads: Vec<E2bFileUpload>,
    pub existing_sandbox_id: Option<String>,
    pub kill_on_close: bool,
    pub limits: E2bLinkLimits,
    pub stderr_sink: Option<StderrSink>,
}

impl fmt::Debug for E2bLinkConfig {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("E2bLinkConfig")
            .field("endpoints", &self.endpoints)
            .field("api_key", &"<redacted>")
            .field("sandbox", &self.sandbox)
            .field("process", &self.process)
            .field("uploads", &self.uploads)
            .field("existing_sandbox_id", &self.existing_sandbox_id)
            .field("kill_on_close", &self.kill_on_close)
            .field("limits", &self.limits)
            .field("has_stderr_sink", &self.stderr_sink.is_some())
            .finish()
    }
}

impl E2bLinkConfig {
    pub fn new(
        endpoints: E2bEndpoints,
        api_key: impl Into<String>,
        process: E2bProcessSpec,
    ) -> Self {
        Self {
            endpoints,
            api_key: api_key.into(),
            sandbox: E2bSandboxSpec::default(),
            process,
            uploads: Vec::new(),
            existing_sandbox_id: None,
            kill_on_close: true,
            limits: E2bLinkLimits::default(),
            stderr_sink: None,
        }
    }

    pub fn connect_existing(
        endpoints: E2bEndpoints,
        api_key: impl Into<String>,
        sandbox_id: impl Into<String>,
        process: E2bProcessSpec,
    ) -> Self {
        Self {
            endpoints,
            api_key: api_key.into(),
            sandbox: E2bSandboxSpec::default(),
            process,
            uploads: Vec::new(),
            existing_sandbox_id: Some(sandbox_id.into()),
            kill_on_close: false,
            limits: E2bLinkLimits::default(),
            stderr_sink: None,
        }
    }

    pub fn validate(&self) -> Result<(), E2bError> {
        self.endpoints.validate()?;
        if self.api_key.trim().is_empty() {
            return Err(E2bError::InvalidConfig("api_key must not be empty".into()));
        }
        self.sandbox.validate()?;
        self.process.validate()?;
        for upload in &self.uploads {
            upload.validate()?;
        }
        if let Some(id) = &self.existing_sandbox_id {
            if id.trim().is_empty() {
                return Err(E2bError::InvalidConfig(
                    "existing_sandbox_id must not be empty".into(),
                ));
            }
        }
        self.limits.validate()?;
        Ok(())
    }
}

fn validate_http_url(url: &Url, field: &str) -> Result<(), E2bError> {
    if !matches!(url.scheme(), "http" | "https") {
        return Err(E2bError::InvalidConfig(format!(
            "{field} must use http or https scheme"
        )));
    }
    if url.host_str().is_none() {
        return Err(E2bError::InvalidConfig(format!("{field} must have a host")));
    }
    if !url.username().is_empty() || url.password().is_some() {
        return Err(E2bError::InvalidConfig(format!(
            "{field} must not embed credentials"
        )));
    }
    Ok(())
}

fn strip_trailing_slash(mut url: Url) -> Url {
    let trimmed = url.path().trim_end_matches('/').to_owned();
    if trimmed.is_empty() {
        url.set_path("");
    } else {
        url.set_path(&trimmed);
    }
    url
}
