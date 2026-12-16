use std::io::{Read, Write};
use std::sync::atomic::{AtomicBool, AtomicUsize, Ordering};
use std::sync::{Arc, Mutex};
use std::time::Duration;

use axum::body::Body;
use axum::extract::{Path, State};
use axum::http::StatusCode;
use axum::routing::{delete, post};
use axum::{Json, Router};
use base64::engine::general_purpose::STANDARD as BASE64;
use base64::Engine;
use bytes::Bytes;
use rutis::host::{BoxFuture, CtxHost, DynPlugin, Effect, FiberState};
use rutis::Ctx;
use rutis_bridge::channel::{Close, Closer, PeerId};
use rutis_bridge::session::{call_service, host_key, HostDispatch, Reply, Value as SessionValue};
use rutis_bridge::{pipe, LocalId, Session};
use rutis_link_e2b::{E2bEndpoints, E2bLinkConfig, E2bLinkPlugin, E2bProcessSpec};
use serde_json::{json, Value};
use tokio::sync::mpsc;
use url::Url;

const TEST_API_KEY: &str = "e2b_test_0123456789abcdef";

fn connect_frame(flags: u8, payload: &[u8]) -> Bytes {
    let mut out = Vec::with_capacity(5 + payload.len());
    out.push(flags);
    out.extend_from_slice(&(payload.len() as u32).to_be_bytes());
    out.extend_from_slice(payload);
    Bytes::from(out)
}

#[derive(Clone, Default)]
struct MockState {
    next_pid: Arc<AtomicUsize>,
    stdin_map: Arc<Mutex<std::collections::HashMap<u32, mpsc::UnboundedSender<Vec<u8>>>>>,
    closers: Arc<Mutex<std::collections::HashMap<u32, Arc<dyn Closer>>>>,
}

struct SyncPipeRead {
    rx: std::sync::mpsc::Receiver<Vec<u8>>,
    buf: Vec<u8>,
    pos: usize,
}

impl Read for SyncPipeRead {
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

struct SyncPipeWrite {
    tx: mpsc::UnboundedSender<Result<Bytes, std::io::Error>>,
}

impl Write for SyncPipeWrite {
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

struct PeerCloser {
    closed: AtomicBool,
    stdin_drop: Mutex<Option<std::sync::mpsc::Sender<Vec<u8>>>>,
}

impl Closer for PeerCloser {
    fn close(&self, _: Close) {
        self.closed.store(true, Ordering::SeqCst);
        let _ = self.stdin_drop.lock().unwrap().take();
    }
}

struct EchoService;

impl HostDispatch for EchoService {
    fn invoke(&self, method: &str, args: SessionValue) -> Reply {
        if method == "echo" {
            return Ok(args);
        }
        Err(rutis_bridge::session::Error::Remote {
            name: "UnknownMethod".into(),
            message: method.into(),
            graph: None,
        })
    }

    fn methods(&self) -> Option<Value> {
        Some(json!({ "echo": "sync" }))
    }
}

struct EchoPlugin;

impl DynPlugin for EchoPlugin {
    fn name(&self) -> &str {
        "Echo"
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

#[tokio::test]
async fn e2b_link_plugin_respects_rutis_max_transfer_environment_variable() {
    // SAFETY: this integration test runs in its own process with a single test function.
    unsafe {
        std::env::set_var("RUTIS_MAX_TRANSFER", "4096");
    }

    let state = MockState {
        next_pid: Arc::new(AtomicUsize::new(10)),
        ..MockState::default()
    };
    let app = Router::new()
        .route(
            "/api/sandboxes",
            post(|| async {
                (
                    StatusCode::CREATED,
                    Json(json!({
                        "sandboxID": "sbx-limit",
                        "templateID": "base",
                        "envdVersion": "0.6.0",
                        "envdAccessToken": "tok"
                    })),
                )
            }),
        )
        .route(
            "/api/sandboxes/{id}",
            delete(|Path(_): Path<String>| async { StatusCode::NO_CONTENT }),
        )
        .route(
            "/envd/process.Process/Start",
            post(|State(state): State<MockState>| async move {
                let pid = state.next_pid.fetch_add(1, Ordering::SeqCst) as u32;
                let (stdout_tx, stdout_rx) =
                    mpsc::unbounded_channel::<Result<Bytes, std::io::Error>>();
                let (stdin_tx, mut stdin_rx) = mpsc::unbounded_channel::<Vec<u8>>();
                let _ = stdout_tx.send(Ok(connect_frame(
                    0x00,
                    &serde_json::to_vec(&json!({ "event": { "start": { "pid": pid } } })).unwrap(),
                )));
                let (sync_tx, sync_rx) = std::sync::mpsc::channel::<Vec<u8>>();
                let closer: Arc<dyn Closer> = Arc::new(PeerCloser {
                    closed: AtomicBool::new(false),
                    stdin_drop: Mutex::new(Some(sync_tx.clone())),
                });
                state.stdin_map.lock().unwrap().insert(pid, stdin_tx);
                state.closers.lock().unwrap().insert(pid, closer.clone());
                tokio::spawn(async move {
                    while let Some(chunk) = stdin_rx.recv().await {
                        if sync_tx.send(chunk).is_err() {
                            break;
                        }
                    }
                });
                let peer_channel = pipe::framed(
                    SyncPipeRead {
                        rx: sync_rx,
                        buf: Vec::new(),
                        pos: 0,
                    },
                    SyncPipeWrite { tx: stdout_tx },
                    closer,
                );
                tokio::spawn(async move {
                    let peer_root = Ctx::root().unwrap();
                    peer_root
                        .provide(LocalId(PeerId::new("sandbox-limit").unwrap()))
                        .unwrap();
                    let _echo = peer_root.plugin(EchoPlugin);
                    let session = peer_root.plugin(Session::new(peer_channel));
                    let mut watch = session.watch();
                    loop {
                        let state = watch.borrow_and_update().state;
                        if matches!(state, FiberState::Failed | FiberState::Disposed) {
                            break;
                        }
                        if watch.changed().await.is_err() {
                            break;
                        }
                    }
                    let _ = peer_root.dispose_self();
                });
                let stream = futures_util::stream::unfold(stdout_rx, |mut rx| async move {
                    rx.recv().await.map(|item| (item, rx))
                });
                (
                    StatusCode::OK,
                    [("content-type", "application/connect+json")],
                    Body::from_stream(stream),
                )
            }),
        )
        .route(
            "/envd/process.Process/SendInput",
            post(
                |State(state): State<MockState>, Json(body): Json<Value>| async move {
                    let pid = body["process"]["pid"].as_u64().unwrap_or(0) as u32;
                    let data = BASE64
                        .decode(body["input"]["stdin"].as_str().unwrap_or(""))
                        .unwrap_or_default();
                    if let Some(tx) = state.stdin_map.lock().unwrap().get(&pid).cloned() {
                        let _ = tx.send(data);
                    }
                    (StatusCode::OK, Json(json!({})))
                },
            ),
        )
        .route(
            "/envd/process.Process/CloseStdin",
            post(
                |State(state): State<MockState>, Json(body): Json<Value>| async move {
                    let pid = body["process"]["pid"].as_u64().unwrap_or(0) as u32;
                    state.stdin_map.lock().unwrap().remove(&pid);
                    if let Some(closer) = state.closers.lock().unwrap().remove(&pid) {
                        closer.close(Close::Done);
                    }
                    (StatusCode::OK, Json(json!({})))
                },
            ),
        )
        .route(
            "/envd/process.Process/SendSignal",
            post(
                |State(state): State<MockState>, Json(body): Json<Value>| async move {
                    let pid = body["process"]["pid"].as_u64().unwrap_or(0) as u32;
                    state.stdin_map.lock().unwrap().remove(&pid);
                    if let Some(closer) = state.closers.lock().unwrap().remove(&pid) {
                        closer.close(Close::Done);
                    }
                    (StatusCode::OK, Json(json!({})))
                },
            ),
        )
        .with_state(state);

    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = listener.local_addr().unwrap();
    tokio::spawn(async move {
        let _ = axum::serve(listener, app).await;
    });

    let endpoints = E2bEndpoints::new(Url::parse(&format!("http://{addr}/api")).unwrap())
        .unwrap()
        .with_sandbox_url(Url::parse(&format!("http://{addr}/envd")).unwrap())
        .unwrap();
    let config = E2bLinkConfig::new(
        endpoints,
        TEST_API_KEY,
        E2bProcessSpec::new("/tmp/endpoint", ["--stdio"]),
    );
    let (plugin, _handle) = E2bLinkPlugin::new(config).unwrap();

    let root = Ctx::root().unwrap();
    root.provide(LocalId(PeerId::new("kernel-limit").unwrap()))
        .unwrap();
    let view = root.plugin(plugin);
    let mut watch = view.watch();
    loop {
        let state = watch.borrow_and_update().state;
        match state {
            FiberState::Active => break,
            FiberState::Failed => panic!("link failed"),
            FiberState::Disposed => panic!("link disposed"),
            _ => watch.changed().await.unwrap(),
        }
    }

    let deadline = tokio::time::Instant::now() + Duration::from_secs(5);
    while root.get_at(&host_key("remoteEcho")).is_none() {
        assert!(tokio::time::Instant::now() < deadline);
        tokio::time::sleep(Duration::from_millis(20)).await;
    }

    let big = "x".repeat(8192);
    let err = call_service::<Value>(&root, "remoteEcho", "echo", (big,))
        .await
        .expect_err("8 KiB call must fail when RUTIS_MAX_TRANSFER=4096");
    let message = err.to_string().to_lowercase();
    assert!(
        message.contains("limit") || message.contains("4096") || message.contains("size"),
        "expected transfer limit error, got {err}"
    );

    view.dispose().await.unwrap();
    let _ = root.dispose_self();
}
