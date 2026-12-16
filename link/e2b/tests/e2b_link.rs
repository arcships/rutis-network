use std::collections::HashMap;
use std::io::{Read, Write};
use std::sync::atomic::{AtomicBool, AtomicUsize, Ordering};
use std::sync::{Arc, Mutex};
use std::time::Duration;

use axum::body::Body;
use axum::extract::{Path, Query, State};
use axum::http::{HeaderMap, StatusCode};
use axum::response::IntoResponse;
use axum::routing::{delete, get, post};
use axum::{Json, Router};
use base64::engine::general_purpose::STANDARD as BASE64;
use base64::Engine;
use bytes::Bytes;
use rutis::host::{BoxFuture, CtxHost, DynPlugin, Effect, FiberState};
use rutis::Ctx;
use rutis_bridge::channel::{ChannelError, Close, Closer, PeerId};
use rutis_bridge::session::{call_service, host_key, HostDispatch, Reply, Value as SessionValue};
use rutis_bridge::{pipe, LocalId, Session};
use rutis_link_e2b::{
    E2bClient, E2bConnection, E2bEndpoints, E2bError, E2bFileUpload, E2bLinkConfig, E2bLinkLimits,
    E2bLinkPlugin, E2bProcessSpec, E2bSandboxSpec,
};
use serde_json::{json, Value};
use tokio::sync::mpsc;
use url::Url;

const TEST_API_KEY: &str = "e2b_test_0123456789abcdef";
const TEST_ENVD_TOKEN: &str = "envd_secret_token_987654";

fn connect_frame(flags: u8, payload: &[u8]) -> Bytes {
    let mut out = Vec::with_capacity(5 + payload.len());
    out.push(flags);
    out.extend_from_slice(&(payload.len() as u32).to_be_bytes());
    out.extend_from_slice(payload);
    Bytes::from(out)
}

#[derive(Clone, Default)]
struct MockState {
    expected_api_key: String,
    fail_start: Arc<AtomicBool>,
    created: Arc<AtomicUsize>,
    killed: Arc<AtomicUsize>,
    renewals: Arc<Mutex<Vec<u64>>>,
    uploads: Arc<Mutex<HashMap<String, Vec<u8>>>>,
    chmod_calls: Arc<Mutex<Vec<Vec<String>>>>,
    signals: Arc<Mutex<Vec<(u32, String)>>>,
    closed_stdin: Arc<Mutex<Vec<u32>>>,
    processes: Arc<Mutex<HashMap<u32, MockProcess>>>,
    next_pid: Arc<AtomicUsize>,
    mode: MockMode,
}

#[derive(Clone, Default)]
enum MockMode {
    #[default]
    RutisPeer,
    Echo,
    ChunkedStdout(Vec<Vec<u8>>),
    StderrAndEcho,
    TruncatedStdout,
    OversizedStdout(usize),
    HangingErrorBody,
    SilentProcess,
    SuddenEndStream,
}

struct MockProcess {
    stdin_tx: mpsc::UnboundedSender<Vec<u8>>,
    stdout_tx: mpsc::UnboundedSender<Result<Bytes, std::io::Error>>,
    close_peer: Option<Arc<dyn Closer>>,
}

struct DuplexPipeRead {
    rx: std::sync::mpsc::Receiver<Vec<u8>>,
    buf: Vec<u8>,
    pos: usize,
}

impl Read for DuplexPipeRead {
    fn read(&mut self, out: &mut [u8]) -> std::io::Result<usize> {
        if self.pos < self.buf.len() {
            let n = (self.buf.len() - self.pos).min(out.len());
            out[..n].copy_from_slice(&self.buf[self.pos..self.pos + n]);
            self.pos += n;
            return Ok(n);
        }
        match self.rx.recv() {
            Ok(chunk) if !chunk.is_empty() => {
                self.buf = chunk;
                self.pos = 0;
                self.read(out)
            }
            _ => Ok(0),
        }
    }
}

struct DuplexPipeWrite {
    tx: mpsc::UnboundedSender<Result<Bytes, std::io::Error>>,
}

impl Write for DuplexPipeWrite {
    fn write(&mut self, buf: &[u8]) -> std::io::Result<usize> {
        let frame = connect_frame(
            0x00,
            &serde_json::to_vec(&json!({
                "event": { "data": { "stdout": BASE64.encode(buf) } }
            }))
            .unwrap(),
        );
        self.tx
            .send(Ok(frame))
            .map_err(|_| std::io::Error::new(std::io::ErrorKind::BrokenPipe, "closed"))?;
        Ok(buf.len())
    }

    fn flush(&mut self) -> std::io::Result<()> {
        Ok(())
    }
}

struct MockPeerCloser {
    cancel: Arc<AtomicBool>,
    stdin_drop: Mutex<Option<std::sync::mpsc::Sender<Vec<u8>>>>,
}

impl Closer for MockPeerCloser {
    fn close(&self, _: Close) {
        self.cancel.store(true, Ordering::SeqCst);
        let _ = self.stdin_drop.lock().unwrap().take();
    }
}

#[derive(Default)]
struct EchoService;

impl HostDispatch for EchoService {
    fn invoke(&self, method: &str, args: SessionValue) -> Reply {
        match method {
            "ping" => {
                let text = args
                    .json()
                    .ok()
                    .and_then(|v| {
                        v.as_str().map(ToOwned::to_owned).or_else(|| {
                            v.as_array()
                                .and_then(|a| a.first()?.as_str().map(ToOwned::to_owned))
                        })
                    })
                    .unwrap_or_default();
                Ok(json!(format!("pong:{text}")).into())
            }
            other => Err(rutis_bridge::session::Error::Remote {
                name: "UnknownMethod".into(),
                message: format!("unknown method {other}"),
                graph: None,
            }),
        }
    }

    fn methods(&self) -> Option<serde_json::Value> {
        Some(json!({ "ping": "sync" }))
    }
}

struct RemoteEchoPlugin;

impl DynPlugin for RemoteEchoPlugin {
    fn name(&self) -> &str {
        "RemoteEcho"
    }

    fn apply<'a>(&'a self, ctx: &'a Ctx) -> BoxFuture<'a, rutis::Result<Effect>> {
        Box::pin(async move {
            ctx.provide_at(
                host_key("remoteEcho"),
                Arc::new(EchoService) as Arc<dyn HostDispatch>,
            )?;
            Ok(Effect::Done)
        })
    }
}

async fn wait_active(view: &rutis::host::FiberView) {
    let mut states = view.watch();
    loop {
        let snapshot = states.borrow_and_update().clone();
        match snapshot.state {
            FiberState::Active => return,
            FiberState::Failed => panic!("fiber failed: {:?}", snapshot.error),
            FiberState::Disposed => panic!("fiber disposed unexpectedly"),
            _ => states.changed().await.expect("watch closed"),
        }
    }
}

async fn start_mock_server(mode: MockMode, fail_start: bool) -> (Url, Url, MockState) {
    let state = MockState {
        expected_api_key: TEST_API_KEY.to_owned(),
        fail_start: Arc::new(AtomicBool::new(fail_start)),
        next_pid: Arc::new(AtomicUsize::new(100)),
        mode,
        ..MockState::default()
    };

    let app = Router::new()
        .route("/api/sandboxes", post(handle_create_sandbox))
        .route("/api/sandboxes/{id}/timeout", post(handle_set_timeout))
        .route("/api/sandboxes/{id}", delete(handle_kill_sandbox))
        .route("/envd/health", get(handle_health))
        .route("/envd/files", post(handle_upload_file))
        .route("/envd/process.Process/Start", post(handle_process_start))
        .route(
            "/envd/process.Process/SendInput",
            post(handle_process_send_input),
        )
        .route(
            "/envd/process.Process/CloseStdin",
            post(handle_process_close_stdin),
        )
        .route(
            "/envd/process.Process/SendSignal",
            post(handle_process_send_signal),
        )
        .with_state(state.clone());

    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = listener.local_addr().unwrap();
    tokio::spawn(async move {
        let _ = axum::serve(listener, app).await;
    });

    let api_url = Url::parse(&format!("http://{addr}/api")).unwrap();
    let sandbox_url = Url::parse(&format!("http://{addr}/envd")).unwrap();
    (api_url, sandbox_url, state)
}

async fn handle_create_sandbox(
    State(state): State<MockState>,
    headers: HeaderMap,
) -> impl IntoResponse {
    let key = headers
        .get("x-api-key")
        .and_then(|v| v.to_str().ok())
        .unwrap_or("");
    if key != state.expected_api_key {
        return (
            StatusCode::UNAUTHORIZED,
            Json(json!({ "message": "invalid api key" })),
        )
            .into_response();
    }
    let idx = state.created.fetch_add(1, Ordering::SeqCst) + 1;
    (
        StatusCode::CREATED,
        Json(json!({
            "sandboxID": format!("sbx-{idx}"),
            "templateID": "base",
            "envdVersion": "0.6.0",
            "envdAccessToken": TEST_ENVD_TOKEN
        })),
    )
        .into_response()
}

async fn handle_set_timeout(
    State(state): State<MockState>,
    Path(_id): Path<String>,
    Json(body): Json<Value>,
) -> impl IntoResponse {
    if let Some(secs) = body.get("timeout").and_then(Value::as_u64) {
        state.renewals.lock().unwrap().push(secs);
    }
    StatusCode::NO_CONTENT
}

async fn handle_kill_sandbox(
    State(state): State<MockState>,
    Path(_id): Path<String>,
) -> impl IntoResponse {
    state.killed.fetch_add(1, Ordering::SeqCst);
    StatusCode::NO_CONTENT
}

async fn handle_health(headers: HeaderMap) -> impl IntoResponse {
    if headers.get("x-access-token").and_then(|v| v.to_str().ok()) != Some(TEST_ENVD_TOKEN) {
        return StatusCode::UNAUTHORIZED;
    }
    StatusCode::OK
}

async fn handle_upload_file(
    State(state): State<MockState>,
    Query(params): Query<HashMap<String, String>>,
    body: Bytes,
) -> impl IntoResponse {
    let path = params.get("path").cloned().unwrap_or_default();
    state
        .uploads
        .lock()
        .unwrap()
        .insert(path.clone(), body.to_vec());
    (
        StatusCode::OK,
        Json(json!([{ "path": path, "name": path }])),
    )
}

async fn handle_process_start(
    State(state): State<MockState>,
    headers: HeaderMap,
    body: Bytes,
) -> impl IntoResponse {
    if headers.get("x-access-token").and_then(|v| v.to_str().ok()) != Some(TEST_ENVD_TOKEN) {
        return (
            StatusCode::UNAUTHORIZED,
            Json(json!({ "code": "unauthenticated", "message": "missing envd token" })),
        )
            .into_response();
    }
    if body.len() < 5 {
        return StatusCode::BAD_REQUEST.into_response();
    }
    let req: Value = serde_json::from_slice(&body[5..]).unwrap();
    let cmd = req["process"]["cmd"].as_str().unwrap_or("");
    let args: Vec<String> = req["process"]["args"]
        .as_array()
        .map(|arr| {
            arr.iter()
                .filter_map(|v| v.as_str().map(ToOwned::to_owned))
                .collect()
        })
        .unwrap_or_default();

    let pid = state.next_pid.fetch_add(1, Ordering::SeqCst) as u32;
    if cmd == "chmod" || cmd == "mkdir" || cmd == "rm" || cmd == "/bin/sh" {
        if cmd == "chmod" {
            state.chmod_calls.lock().unwrap().push(args);
        } else if cmd == "rm" {
            if let Some(stage) = args.last() {
                let prefix = format!("{stage}/");
                state
                    .uploads
                    .lock()
                    .unwrap()
                    .retain(|path, _| !path.starts_with(&prefix) && path != stage);
            }
        } else if cmd == "/bin/sh" && args.len() >= 6 {
            let out_path = args[3].clone();
            let stage_dir = args[4].clone();
            let mut combined = Vec::new();
            let mut uploads = state.uploads.lock().unwrap();
            for part in &args[5..] {
                if let Some(chunk) = uploads.get(part) {
                    combined.extend_from_slice(chunk);
                }
            }
            let prefix = format!("{stage_dir}/");
            uploads.retain(|path, _| !path.starts_with(&prefix) && path != &stage_dir);
            uploads.insert(out_path, combined);
        }
        let frames = vec![
            connect_frame(
                0x00,
                &serde_json::to_vec(&json!({"event": {"start": {"pid": pid}}})).unwrap(),
            ),
            connect_frame(
                0x00,
                &serde_json::to_vec(
                    &json!({"event": {"end": {"exitCode": 0, "exited": true, "status": "ok"}}}),
                )
                .unwrap(),
            ),
            connect_frame(0x02, b"{}"),
        ];
        let stream =
            futures_util::stream::iter(frames.into_iter().map(Ok::<Bytes, std::io::Error>));
        return (
            StatusCode::OK,
            [("content-type", "application/connect+json")],
            Body::from_stream(stream),
        )
            .into_response();
    }

    if matches!(state.mode, MockMode::HangingErrorBody) {
        let (_tx, rx) = mpsc::unbounded_channel::<Result<Bytes, std::io::Error>>();
        let stream = futures_util::stream::pending::<Result<Bytes, std::io::Error>>();
        let _ = rx;
        return (StatusCode::BAD_GATEWAY, Body::from_stream(stream)).into_response();
    }

    if state.fail_start.load(Ordering::SeqCst) {
        return (
            StatusCode::INTERNAL_SERVER_ERROR,
            Json(json!({ "code": "unavailable", "message": "failed to spawn" })),
        )
            .into_response();
    }

    let (stdout_tx, stdout_rx) = mpsc::unbounded_channel::<Result<Bytes, std::io::Error>>();
    let (stdin_tx, mut stdin_rx) = mpsc::unbounded_channel::<Vec<u8>>();

    let _ = stdout_tx.send(Ok(connect_frame(
        0x00,
        &serde_json::to_vec(&json!({ "event": { "start": { "pid": pid } } })).unwrap(),
    )));

    let mut close_peer: Option<Arc<dyn Closer>> = None;
    match state.mode.clone() {
        MockMode::RutisPeer => {
            let (sync_tx, sync_rx) = std::sync::mpsc::channel::<Vec<u8>>();
            let peer_closer = Arc::new(MockPeerCloser {
                cancel: Arc::new(AtomicBool::new(false)),
                stdin_drop: Mutex::new(Some(sync_tx.clone())),
            });
            close_peer = Some(peer_closer.clone());
            tokio::spawn(async move {
                while let Some(chunk) = stdin_rx.recv().await {
                    if sync_tx.send(chunk).is_err() {
                        break;
                    }
                }
            });
            let reader = DuplexPipeRead {
                rx: sync_rx,
                buf: Vec::new(),
                pos: 0,
            };
            let writer = DuplexPipeWrite {
                tx: stdout_tx.clone(),
            };
            let peer_channel = pipe::framed(reader, writer, peer_closer);
            tokio::spawn(async move {
                let peer_root = Ctx::root().unwrap();
                peer_root
                    .provide(LocalId(PeerId::new("sandbox-peer").unwrap()))
                    .unwrap();
                let echo_view = peer_root.plugin(RemoteEchoPlugin);
                wait_active(&echo_view).await;
                let session_view = peer_root.plugin(Session::new(peer_channel));
                let _ = tokio::time::timeout(Duration::from_secs(10), async {
                    let mut states = session_view.watch();
                    loop {
                        let state = states.borrow_and_update().state;
                        if matches!(state, FiberState::Failed | FiberState::Disposed) {
                            break;
                        }
                        if states.changed().await.is_err() {
                            break;
                        }
                    }
                })
                .await;
                let _ = peer_root.dispose_self();
            });
        }
        MockMode::Echo => {
            let tx = stdout_tx.clone();
            tokio::spawn(async move {
                while let Some(bytes) = stdin_rx.recv().await {
                    let frame = connect_frame(
                        0x00,
                        &serde_json::to_vec(&json!({
                            "event": { "data": { "stdout": BASE64.encode(&bytes) } }
                        }))
                        .unwrap(),
                    );
                    if tx.send(Ok(frame)).is_err() {
                        break;
                    }
                }
                let _ = tx.send(Ok(connect_frame(
                    0x00,
                    &serde_json::to_vec(&json!({
                        "event": { "end": { "exitCode": 0, "exited": true, "status": "ok" } }
                    }))
                    .unwrap(),
                )));
                let _ = tx.send(Ok(connect_frame(0x02, b"{}")));
            });
        }
        MockMode::StderrAndEcho => {
            let tx = stdout_tx.clone();
            tokio::spawn(async move {
                let _ = tx.send(Ok(connect_frame(
                    0x00,
                    &serde_json::to_vec(&json!({
                        "event": { "data": { "stderr": BASE64.encode(b"diagnostic-log\n") } }
                    }))
                    .unwrap(),
                )));
                let _ = tx.send(Ok(connect_frame(
                    0x00,
                    &serde_json::to_vec(&json!({ "event": { "keepalive": {} } })).unwrap(),
                )));
                while let Some(bytes) = stdin_rx.recv().await {
                    let frame = connect_frame(
                        0x00,
                        &serde_json::to_vec(&json!({
                            "event": { "data": { "stdout": BASE64.encode(&bytes) } }
                        }))
                        .unwrap(),
                    );
                    if tx.send(Ok(frame)).is_err() {
                        break;
                    }
                }
            });
        }
        MockMode::ChunkedStdout(chunks) => {
            let tx = stdout_tx.clone();
            tokio::spawn(async move {
                for chunk in chunks {
                    let _ = tx.send(Ok(connect_frame(
                        0x00,
                        &serde_json::to_vec(&json!({
                            "event": { "data": { "stdout": BASE64.encode(&chunk) } }
                        }))
                        .unwrap(),
                    )));
                }
                let _ = tx.send(Ok(connect_frame(
                    0x00,
                    &serde_json::to_vec(&json!({
                        "event": { "end": { "exitCode": 0, "exited": true, "status": "ok" } }
                    }))
                    .unwrap(),
                )));
                let _ = tx.send(Ok(connect_frame(0x02, b"{}")));
            });
        }
        MockMode::TruncatedStdout => {
            let tx = stdout_tx.clone();
            tokio::spawn(async move {
                let _ = tx.send(Ok(connect_frame(
                    0x00,
                    &serde_json::to_vec(&json!({
                        "event": { "data": { "stdout": BASE64.encode(b"{\"partial\":true") } }
                    }))
                    .unwrap(),
                )));
                let _ = tx.send(Ok(connect_frame(
                    0x00,
                    &serde_json::to_vec(&json!({
                        "event": { "end": { "exitCode": 0, "exited": true, "status": "ok" } }
                    }))
                    .unwrap(),
                )));
                let _ = tx.send(Ok(connect_frame(0x02, b"{}")));
            });
        }
        MockMode::OversizedStdout(size) => {
            let tx = stdout_tx.clone();
            tokio::spawn(async move {
                let mut payload = vec![b'a'; size];
                payload.push(b'\n');
                let _ = tx.send(Ok(connect_frame(
                    0x00,
                    &serde_json::to_vec(&json!({
                        "event": { "data": { "stdout": BASE64.encode(&payload) } }
                    }))
                    .unwrap(),
                )));
            });
        }
        MockMode::HangingErrorBody => {}
        MockMode::SilentProcess => {}
        MockMode::SuddenEndStream => {
            let _ = stdout_tx.send(Ok(connect_frame(0x02, b"{}")));
        }
    }

    state.processes.lock().unwrap().insert(
        pid,
        MockProcess {
            stdin_tx,
            stdout_tx,
            close_peer,
        },
    );

    let stream = tokio_stream_from_rx(stdout_rx);
    (
        StatusCode::OK,
        [("content-type", "application/connect+json")],
        Body::from_stream(stream),
    )
        .into_response()
}

fn tokio_stream_from_rx(
    rx: mpsc::UnboundedReceiver<Result<Bytes, std::io::Error>>,
) -> impl futures_util::Stream<Item = Result<Bytes, std::io::Error>> + Send + 'static {
    futures_util::stream::unfold(rx, |mut rx| async move {
        rx.recv().await.map(|item| (item, rx))
    })
}

async fn handle_process_send_input(
    State(state): State<MockState>,
    Json(body): Json<Value>,
) -> impl IntoResponse {
    let pid = body["process"]["pid"].as_u64().unwrap_or(0) as u32;
    let stdin_b64 = body["input"]["stdin"].as_str().unwrap_or("");
    let bytes = BASE64.decode(stdin_b64).unwrap_or_default();
    let tx = state
        .processes
        .lock()
        .unwrap()
        .get(&pid)
        .map(|p| p.stdin_tx.clone());
    match tx {
        Some(tx) if tx.send(bytes).is_ok() => (StatusCode::OK, Json(json!({}))).into_response(),
        _ => (
            StatusCode::NOT_FOUND,
            Json(json!({ "code": "not_found", "message": "process gone" })),
        )
            .into_response(),
    }
}

async fn handle_process_close_stdin(
    State(state): State<MockState>,
    Json(body): Json<Value>,
) -> impl IntoResponse {
    let pid = body["process"]["pid"].as_u64().unwrap_or(0) as u32;
    state.closed_stdin.lock().unwrap().push(pid);
    if let Some(proc) = state.processes.lock().unwrap().remove(&pid) {
        drop(proc.stdin_tx);
        if let Some(closer) = proc.close_peer {
            closer.close(Close::Done);
        }
    }
    (StatusCode::OK, Json(json!({}))).into_response()
}

async fn handle_process_send_signal(
    State(state): State<MockState>,
    Json(body): Json<Value>,
) -> impl IntoResponse {
    let pid = body["process"]["pid"].as_u64().unwrap_or(0) as u32;
    let signal = body["signal"].as_str().unwrap_or("").to_owned();
    state.signals.lock().unwrap().push((pid, signal));
    if let Some(proc) = state.processes.lock().unwrap().remove(&pid) {
        if let Some(closer) = proc.close_peer {
            closer.close(Close::Done);
        }
        let _ = proc.stdout_tx.send(Ok(connect_frame(
            0x00,
            &serde_json::to_vec(&json!({
                "event": { "end": { "exitCode": 137, "exited": true, "status": "killed" } }
            }))
            .unwrap(),
        )));
        let _ = proc.stdout_tx.send(Ok(connect_frame(0x02, b"{}")));
    }
    (StatusCode::OK, Json(json!({}))).into_response()
}

#[tokio::test]
async fn e2b_link_plugin_mounts_rutis_session_renews_and_kills_on_unload() {
    let (api_url, sandbox_url, state) = start_mock_server(MockMode::RutisPeer, false).await;
    let endpoints = E2bEndpoints::new(api_url)
        .unwrap()
        .with_sandbox_url(sandbox_url)
        .unwrap();
    let mut config = E2bLinkConfig::new(
        endpoints,
        TEST_API_KEY,
        E2bProcessSpec::new("/tmp/remote-endpoint", ["--stdio"]),
    );
    config.uploads.push(
        E2bFileUpload::new("/tmp/remote-endpoint", b"#!/bin/sh\necho ok\n".to_vec())
            .executable(true),
    );
    config.limits.upload_chunk_bytes = 6;
    config.sandbox = E2bSandboxSpec {
        timeout: Duration::from_secs(60),
        renew_interval: Some(Duration::from_secs(1)),
        renew_timeout: Duration::from_secs(600),
        ..E2bSandboxSpec::default()
    };

    let (plugin, handle) = E2bLinkPlugin::new(config).unwrap();
    let root = Ctx::root().unwrap();
    root.provide(LocalId(PeerId::new("kernel-local").unwrap()))
        .unwrap();
    let link_view = root.plugin(plugin);
    wait_active(&link_view).await;

    assert_eq!(handle.sandbox_id().await.as_deref(), Some("sbx-1"));
    assert!(handle.pid().await.is_some());
    assert_eq!(
        state
            .uploads
            .lock()
            .unwrap()
            .get("/tmp/remote-endpoint")
            .map(Vec::as_slice),
        Some(b"#!/bin/sh\necho ok\n".as_slice())
    );
    assert_eq!(state.chmod_calls.lock().unwrap().len(), 1);

    let deadline = tokio::time::Instant::now() + Duration::from_secs(5);
    loop {
        if root.get_at(&host_key("remoteEcho")).is_some() {
            break;
        }
        assert!(
            tokio::time::Instant::now() < deadline,
            "timed out waiting for remoteEcho service on host root"
        );
        tokio::time::sleep(Duration::from_millis(20)).await;
    }
    let reply: String = call_service(&root, "remoteEcho", "ping", ("hello-e2b",))
        .await
        .expect("remote RPC should succeed");
    assert_eq!(reply, "pong:hello-e2b");

    tokio::time::sleep(Duration::from_millis(1200)).await;
    assert!(
        state.renewals.lock().unwrap().contains(&600),
        "periodic renewal should call set_timeout(600)"
    );

    link_view.dispose().await.unwrap();
    assert_eq!(handle.sandbox_id().await, None);
    assert_eq!(state.killed.load(Ordering::SeqCst), 1);
    let _ = root.dispose_self();
}

#[tokio::test]
async fn channel_handles_sticky_split_chunked_stderr_and_clean_eof() {
    let (api_url, sandbox_url, _) = start_mock_server(
        MockMode::ChunkedStdout(vec![b"{\"a\":".to_vec(), b"1}\n{\"b\":2}\n\n".to_vec()]),
        false,
    )
    .await;
    let endpoints = E2bEndpoints::new(api_url)
        .unwrap()
        .with_sandbox_url(sandbox_url)
        .unwrap();
    let config = E2bLinkConfig::new(
        endpoints,
        TEST_API_KEY,
        E2bProcessSpec::new("cat", Vec::<String>::new()),
    );
    let conn = E2bConnection::open(config).await.unwrap();
    let mut recv = conn.channel.receiver;
    let mut send = conn.channel.sender;

    let lines = tokio::task::spawn_blocking(move || {
        let a = recv.recv().unwrap().unwrap();
        let b = recv.recv().unwrap().unwrap();
        let c = recv.recv().unwrap().unwrap();
        let end = recv.recv().unwrap();
        let after_eof = send.send(b"{\"late\":true}");
        (a, b, c, end, after_eof)
    })
    .await
    .unwrap();
    assert_eq!(lines.0, b"{\"a\":1}");
    assert_eq!(lines.1, b"{\"b\":2}");
    assert_eq!(lines.2, b"");
    assert_eq!(lines.3, None);
    assert!(lines.4.is_err(), "no half-close after remote EOF");
    conn.guard.close_and_cleanup().await;
}

#[tokio::test]
async fn channel_chunks_outbound_stdin_and_routes_stderr_separately() {
    let (api_url, sandbox_url, _) = start_mock_server(MockMode::StderrAndEcho, false).await;
    let endpoints = E2bEndpoints::new(api_url)
        .unwrap()
        .with_sandbox_url(sandbox_url)
        .unwrap();
    let stderr_buf = Arc::new(Mutex::new(Vec::<u8>::new()));
    let sink_buf = stderr_buf.clone();
    let mut config = E2bLinkConfig::new(
        endpoints,
        TEST_API_KEY,
        E2bProcessSpec::new("cat", Vec::<String>::new()),
    );
    config.limits = E2bLinkLimits {
        stdin_chunk_bytes: 17,
        ..E2bLinkLimits::default()
    };
    config.stderr_sink = Some(Arc::new(move |bytes| {
        sink_buf.lock().unwrap().extend_from_slice(bytes);
    }));
    let conn = E2bConnection::open(config).await.unwrap();
    let payload =
        b"{\"payload\":\"0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ\"}"
            .to_vec();
    let mut sender = conn.channel.sender;
    let mut receiver = conn.channel.receiver;
    let expected = payload.clone();

    let received = tokio::task::spawn_blocking(move || {
        sender.send(&payload).unwrap();
        receiver.recv().unwrap().unwrap()
    })
    .await
    .unwrap();
    assert_eq!(received, expected);
    assert_eq!(stderr_buf.lock().unwrap().as_slice(), b"diagnostic-log\n");
    conn.guard.close_and_cleanup().await;
}

#[tokio::test]
async fn channel_rejects_oversized_and_truncated_frames() {
    let (api_url, sandbox_url, _) = start_mock_server(MockMode::OversizedStdout(32), false).await;
    let endpoints = E2bEndpoints::new(api_url)
        .unwrap()
        .with_sandbox_url(sandbox_url)
        .unwrap();
    let mut config = E2bLinkConfig::new(
        endpoints,
        TEST_API_KEY,
        E2bProcessSpec::new("cat", Vec::<String>::new()),
    );
    config.limits.max_message = 16;
    let conn = E2bConnection::open(config).await.unwrap();
    let mut recv = conn.channel.receiver;
    let res = tokio::task::spawn_blocking(move || recv.recv())
        .await
        .unwrap();
    assert!(matches!(res, Err(ChannelError::Closed { ref reason }) if reason.contains("limit")));
    conn.guard.close_and_cleanup().await;

    let (api_url, sandbox_url, _) = start_mock_server(MockMode::TruncatedStdout, false).await;
    let endpoints = E2bEndpoints::new(api_url)
        .unwrap()
        .with_sandbox_url(sandbox_url)
        .unwrap();
    let config = E2bLinkConfig::new(
        endpoints,
        TEST_API_KEY,
        E2bProcessSpec::new("cat", Vec::<String>::new()),
    );
    let conn = E2bConnection::open(config).await.unwrap();
    let mut recv = conn.channel.receiver;
    let res = tokio::task::spawn_blocking(move || recv.recv())
        .await
        .unwrap();
    assert!(
        matches!(res, Err(ChannelError::Closed { ref reason }) if reason.contains("inside a message"))
    );
    conn.guard.close_and_cleanup().await;
}

#[tokio::test]
async fn auth_rejection_and_start_failure_cleanup_do_not_leak_secrets_or_sandboxes() {
    let (api_url, sandbox_url, state) = start_mock_server(MockMode::Echo, false).await;
    let endpoints = E2bEndpoints::new(api_url.clone())
        .unwrap()
        .with_sandbox_url(sandbox_url.clone())
        .unwrap();
    let bad_config = E2bLinkConfig::new(
        endpoints,
        "e2b_wrong_key_secret",
        E2bProcessSpec::new("cat", Vec::<String>::new()),
    );
    let debug_str = format!("{bad_config:?}");
    assert!(!debug_str.contains("e2b_wrong_key_secret"));

    let err = E2bConnection::open(bad_config).await.err().unwrap();
    assert!(matches!(err, E2bError::AuthRejected { status: 401, .. }));
    assert!(matches!(
        err.into_connect_error(),
        rutis_bridge::ConnectError::AuthRejected { .. }
    ));
    assert_eq!(state.created.load(Ordering::SeqCst), 0);

    let (api_url, sandbox_url, state) = start_mock_server(MockMode::Echo, true).await;
    let endpoints = E2bEndpoints::new(api_url)
        .unwrap()
        .with_sandbox_url(sandbox_url)
        .unwrap();
    let config = E2bLinkConfig::new(
        endpoints,
        TEST_API_KEY,
        E2bProcessSpec::new("cat", Vec::<String>::new()),
    );
    let err = E2bConnection::open(config).await.err().unwrap();
    assert!(matches!(
        err,
        E2bError::Transport(_) | E2bError::Http { .. }
    ));
    assert_eq!(state.created.load(Ordering::SeqCst), 1);
    assert_eq!(
        state.killed.load(Ordering::SeqCst),
        1,
        "sandbox must be killed if process start fails"
    );
}

#[tokio::test]
async fn create_without_envd_domain_kills_created_sandbox_and_preserves_error() {
    let (api_url, _sandbox_url, state) = start_mock_server(MockMode::Echo, false).await;
    let endpoints = E2bEndpoints::new(api_url).unwrap();
    let config = E2bLinkConfig::new(
        endpoints,
        TEST_API_KEY,
        E2bProcessSpec::new("cat", Vec::<String>::new()),
    );
    let err = E2bConnection::open(config).await.err().unwrap();
    assert!(matches!(err, E2bError::InvalidConfig(_)));
    assert_eq!(state.created.load(Ordering::SeqCst), 1);
    assert_eq!(
        state.killed.load(Ordering::SeqCst),
        1,
        "created sandbox must be deleted when envd URL resolution fails"
    );
}

#[tokio::test]
async fn start_timeout_covers_hanging_error_body_and_cleans_up_sandbox() {
    let (api_url, sandbox_url, state) = start_mock_server(MockMode::HangingErrorBody, false).await;
    let endpoints = E2bEndpoints::new(api_url)
        .unwrap()
        .with_sandbox_url(sandbox_url)
        .unwrap();
    let mut config = E2bLinkConfig::new(
        endpoints,
        TEST_API_KEY,
        E2bProcessSpec::new("cat", Vec::<String>::new()),
    );
    config.limits.start_timeout = Duration::from_millis(120);
    config.limits.request_timeout = Duration::from_millis(500);

    let started = tokio::time::Instant::now();
    let err = E2bConnection::open(config).await.err().unwrap();
    assert!(matches!(err, E2bError::Timeout(_)));
    assert!(
        started.elapsed() < Duration::from_secs(2),
        "start_timeout must bound hanging error response bodies"
    );
    assert_eq!(state.created.load(Ordering::SeqCst), 1);
    assert_eq!(state.killed.load(Ordering::SeqCst), 1);
}

#[tokio::test]
async fn run_command_timeout_kills_silent_remote_process() {
    let (api_url, sandbox_url, state) = start_mock_server(MockMode::SilentProcess, false).await;
    let endpoints = E2bEndpoints::new(api_url)
        .unwrap()
        .with_sandbox_url(sandbox_url)
        .unwrap();
    let client = E2bClient::new(endpoints, TEST_API_KEY, Duration::from_secs(5)).unwrap();
    let sandbox = client
        .create_sandbox(&E2bSandboxSpec::default())
        .await
        .unwrap();

    let err = client
        .run_command(
            &sandbox,
            &E2bProcessSpec::new("sleep", ["60"]),
            Duration::from_millis(150),
        )
        .await
        .err()
        .unwrap();
    assert!(matches!(err, E2bError::Timeout(_)));
    let signals = state.signals.lock().unwrap().clone();
    assert_eq!(signals.len(), 1);
    assert_eq!(signals[0].1, "SIGNAL_SIGKILL");
}

#[tokio::test]
async fn stream_end_without_process_end_event_fails_channel_and_cleans_up_process() {
    let (api_url, sandbox_url, state) = start_mock_server(MockMode::SuddenEndStream, false).await;
    let endpoints = E2bEndpoints::new(api_url)
        .unwrap()
        .with_sandbox_url(sandbox_url)
        .unwrap();
    let mut config = E2bLinkConfig::new(
        endpoints,
        TEST_API_KEY,
        E2bProcessSpec::new("cat", Vec::<String>::new()),
    );
    config.kill_on_close = false;

    let conn = E2bConnection::open(config).await.unwrap();
    let mut recv = conn.channel.receiver;
    let res = tokio::task::spawn_blocking(move || recv.recv())
        .await
        .unwrap();
    assert!(
        matches!(res, Err(ChannelError::Closed { ref reason }) if reason.contains("without an end event")),
        "missing ProcessEvent::End must surface as abnormal closure, got {res:?}"
    );
    conn.guard.close_and_cleanup().await;
    assert_eq!(state.closed_stdin.lock().unwrap().len(), 1);
    assert_eq!(state.signals.lock().unwrap().len(), 1);
    assert_eq!(state.killed.load(Ordering::SeqCst), 0);
}

#[test]
fn renew_interval_must_be_less_than_initial_sandbox_timeout() {
    let spec = E2bSandboxSpec {
        timeout: Duration::from_secs(1),
        renew_interval: Some(Duration::from_secs(2)),
        renew_timeout: Duration::from_secs(5),
        ..E2bSandboxSpec::default()
    };
    let err = spec.validate().unwrap_err();
    assert!(matches!(err, E2bError::InvalidConfig(msg) if msg.contains("less than")));

    let equal_spec = E2bSandboxSpec {
        timeout: Duration::from_secs(2),
        renew_interval: Some(Duration::from_secs(2)),
        renew_timeout: Duration::from_secs(5),
        ..E2bSandboxSpec::default()
    };
    assert!(matches!(
        equal_spec.validate().unwrap_err(),
        E2bError::InvalidConfig(_)
    ));
}

#[tokio::test]
async fn chunked_upload_isolates_stage_dirs_across_concurrent_uploads_and_preserves_existing_files()
{
    let (api_url, sandbox_url, state) = start_mock_server(MockMode::Echo, false).await;
    let endpoints = E2bEndpoints::new(api_url)
        .unwrap()
        .with_sandbox_url(sandbox_url)
        .unwrap();

    state.uploads.lock().unwrap().insert(
        "/tmp/endpoint.rutis-part-000000".into(),
        b"keep-me".to_vec(),
    );

    let payload_a = b"AAAAAAAAAAAA111111111111".to_vec();
    let payload_b = b"BBBBBBBBBBBB222222222222".to_vec();

    let mut cfg_a = E2bLinkConfig::new(
        endpoints.clone(),
        TEST_API_KEY,
        E2bProcessSpec::new("cat", Vec::<String>::new()),
    );
    cfg_a
        .uploads
        .push(E2bFileUpload::new("/tmp/endpoint", payload_a.clone()));
    cfg_a.limits.upload_chunk_bytes = 5;

    let mut cfg_b = E2bLinkConfig::new(
        endpoints,
        TEST_API_KEY,
        E2bProcessSpec::new("cat", Vec::<String>::new()),
    );
    cfg_b
        .uploads
        .push(E2bFileUpload::new("/tmp/endpoint", payload_b.clone()));
    cfg_b.limits.upload_chunk_bytes = 5;

    let (conn_a, conn_b) = tokio::join!(E2bConnection::open(cfg_a), E2bConnection::open(cfg_b));
    let conn_a = conn_a.unwrap();
    let conn_b = conn_b.unwrap();

    {
        let uploads = state.uploads.lock().unwrap();
        assert_eq!(
            uploads
                .get("/tmp/endpoint.rutis-part-000000")
                .map(Vec::as_slice),
            Some(b"keep-me".as_slice()),
            "pre-existing sibling file must not be overwritten or deleted"
        );
        let assembled = uploads.get("/tmp/endpoint").expect("assembled file exists");
        assert!(
            assembled == &payload_a || assembled == &payload_b,
            "concurrent chunked uploads must not mix chunks, got {:?}",
            String::from_utf8_lossy(assembled)
        );
        assert!(
            !uploads.keys().any(|path| path.contains(".rutis-upload-")),
            "staging directories must be cleaned up"
        );
    }

    conn_a.guard.close_and_cleanup().await;
    conn_b.guard.close_and_cleanup().await;
}

#[tokio::test]
async fn dropping_open_future_before_start_stops_background_renewal_task() {
    let (api_url, sandbox_url, state) = start_mock_server(MockMode::HangingErrorBody, false).await;
    let endpoints = E2bEndpoints::new(api_url)
        .unwrap()
        .with_sandbox_url(sandbox_url)
        .unwrap();
    let mut config = E2bLinkConfig::new(
        endpoints,
        TEST_API_KEY,
        E2bProcessSpec::new("cat", Vec::<String>::new()),
    );
    config.sandbox = E2bSandboxSpec {
        timeout: Duration::from_secs(60),
        renew_interval: Some(Duration::from_secs(1)),
        renew_timeout: Duration::from_secs(120),
        ..E2bSandboxSpec::default()
    };
    config.limits.start_timeout = Duration::from_secs(10);

    let timed_out =
        tokio::time::timeout(Duration::from_millis(250), E2bConnection::open(config)).await;
    assert!(
        timed_out.is_err(),
        "outer timeout should drop open() future"
    );

    tokio::time::sleep(Duration::from_millis(1400)).await;
    assert!(
        state.renewals.lock().unwrap().is_empty(),
        "dropping open() before completion must cancel background renewal"
    );
}

#[tokio::test]
#[ignore = "requires E2B_API_KEY, E2B_API_URL, and E2B_SANDBOX_URL environment variables"]
async fn live_e2b_sandbox_stdio_channel_smoke() {
    let api_key = std::env::var("E2B_API_KEY").expect("E2B_API_KEY must be set");
    let api_url =
        Url::parse(&std::env::var("E2B_API_URL").expect("E2B_API_URL must be set")).unwrap();
    let sandbox_url =
        Url::parse(&std::env::var("E2B_SANDBOX_URL").expect("E2B_SANDBOX_URL must be set"))
            .unwrap();
    let template = std::env::var("E2B_TEMPLATE").unwrap_or_else(|_| "base".to_owned());

    let endpoints = E2bEndpoints::new(api_url)
        .unwrap()
        .with_sandbox_url(sandbox_url)
        .unwrap();
    let client =
        E2bClient::new(endpoints.clone(), api_key.clone(), Duration::from_secs(60)).unwrap();
    let spec = E2bSandboxSpec {
        template: template.clone(),
        timeout: Duration::from_secs(60),
        ..E2bSandboxSpec::default()
    };

    let sandbox = client.create_sandbox(&spec).await.unwrap();
    let sandbox_debug = format!("{sandbox:?}");
    assert!(!sandbox_debug.contains(&api_key));

    let result = async {
        let pwd = client
            .run_command(
                &sandbox,
                &E2bProcessSpec::new("pwd", Vec::<String>::new()),
                Duration::from_secs(30),
            )
            .await?;
        assert_eq!(pwd.exit_code, 0);
        assert!(!String::from_utf8_lossy(&pwd.stdout).trim().is_empty());

        let mut config = E2bLinkConfig::connect_existing(
            endpoints,
            api_key,
            sandbox.sandbox_id.clone(),
            E2bProcessSpec::new("/tmp/e2b-link-echo.sh", Vec::<String>::new()),
        );
        config.uploads.push(
            E2bFileUpload::new("/tmp/e2b-link-echo.sh", b"#!/bin/sh\nexec cat\n".to_vec())
                .executable(true),
        );
        config.sandbox.template = template;
        config.sandbox.timeout = Duration::from_secs(60);
        config.limits.stdin_chunk_bytes = 8 * 1024;
        let conn = E2bConnection::open(config).await?;
        let mut sender = conn.channel.sender;
        let mut receiver = conn.channel.receiver;
        let small = br#"{"type":"ping","seq":1}"#.to_vec();
        let big = format!(r#"{{"type":"big","pad":"{}"}}"#, "x".repeat(32 * 1024)).into_bytes();
        let expected_small = small.clone();
        let expected_big = big.clone();
        let (got_small, got_big) = tokio::task::spawn_blocking(move || {
            sender.send(&small).unwrap();
            let first = receiver.recv().unwrap().unwrap();
            sender.send(&big).unwrap();
            let second = receiver.recv().unwrap().unwrap();
            (first, second)
        })
        .await
        .unwrap();
        assert_eq!(got_small, expected_small);
        assert_eq!(got_big, expected_big);

        conn.guard.set_timeout(Duration::from_secs(600)).await?;
        conn.guard.close_and_cleanup().await;
        Ok::<(), E2bError>(())
    }
    .await;

    let killed = client.kill_sandbox(&sandbox.sandbox_id).await.unwrap();
    assert!(killed);
    result.unwrap();
}
