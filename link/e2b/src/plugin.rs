use std::sync::atomic::{AtomicBool, AtomicU64, Ordering};
use std::sync::Arc;
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use rutis::host::{BoxFuture, DynPlugin, Effect, ErrorKind, FiberState, FiberView};
use rutis::Ctx;
use rutis_bridge::session::SessionOptions;
use rutis_bridge::{Channel, Close, Session};
use tokio::sync::Mutex;
use tokio_util::sync::CancellationToken;
use tokio_util::task::TaskTracker;

use crate::channel::{channel_from_process, E2bChannelHandle};
use crate::client::{E2bClient, SandboxInstance};
use crate::config::{E2bLinkConfig, E2bProcessSpec};
use crate::E2bError;

const SANDBOX_KILL_TIMEOUT: Duration = Duration::from_secs(15);
const STAGE_CLEANUP_TIMEOUT: Duration = Duration::from_secs(5);
static UPLOAD_STAGE_SEQ: AtomicU64 = AtomicU64::new(0);

pub struct E2bConnection {
    pub channel: Channel,
    pub guard: E2bSandboxGuard,
}

#[derive(Clone)]
pub struct E2bSandboxGuard {
    client: E2bClient,
    sandbox: SandboxInstance,
    channel: E2bChannelHandle,
    kill_on_close: bool,
    renew_cancel: CancellationToken,
    renew_tasks: TaskTracker,
    cleaned_up: Arc<AtomicBool>,
}

impl E2bSandboxGuard {
    pub fn sandbox_id(&self) -> &str {
        &self.sandbox.sandbox_id
    }

    pub fn sandbox(&self) -> &SandboxInstance {
        &self.sandbox
    }

    pub fn pid(&self) -> u32 {
        self.channel.pid()
    }

    pub async fn set_timeout(&self, timeout: Duration) -> Result<(), E2bError> {
        self.client
            .set_timeout(&self.sandbox.sandbox_id, timeout)
            .await
    }

    pub async fn close_and_cleanup(&self) {
        if self.cleaned_up.swap(true, Ordering::AcqRel) {
            return;
        }
        self.renew_cancel.cancel();
        self.renew_tasks.close();
        self.channel.close(Close::Done);
        self.channel.wait_closed().await;
        self.renew_tasks.wait().await;
        if self.kill_on_close {
            let _ = tokio::time::timeout(
                SANDBOX_KILL_TIMEOUT,
                self.client.kill_sandbox(&self.sandbox.sandbox_id),
            )
            .await;
        }
    }
}

impl E2bConnection {
    pub async fn open(config: E2bLinkConfig) -> Result<Self, E2bError> {
        config.validate()?;
        let runtime = tokio::runtime::Handle::current();
        let client = E2bClient::new(
            config.endpoints.clone(),
            config.api_key.clone(),
            config.limits.request_timeout,
        )?;
        let created_by_us = config.existing_sandbox_id.is_none();
        let sandbox = match &config.existing_sandbox_id {
            Some(sandbox_id) => {
                client
                    .connect_sandbox(sandbox_id, config.sandbox.timeout)
                    .await?
            }
            None => {
                client
                    .create_sandbox_with_cleanup(
                        &config.sandbox,
                        config.kill_on_close,
                        SANDBOX_KILL_TIMEOUT,
                    )
                    .await?
            }
        };

        let renew_cancel = CancellationToken::new();
        let renew_drop_guard = renew_cancel.clone().drop_guard();
        let renew_tasks = TaskTracker::new();
        if let Some(interval) = config.sandbox.renew_interval {
            let renew_client = client.clone();
            let sandbox_id = sandbox.sandbox_id.clone();
            let renew_timeout = config.sandbox.renew_timeout;
            let cancel = renew_cancel.clone();
            renew_tasks.spawn_on(
                async move {
                    let Some(first_tick) = tokio::time::Instant::now().checked_add(interval) else {
                        return;
                    };
                    let mut ticker = tokio::time::interval_at(first_tick, interval);
                    ticker.set_missed_tick_behavior(tokio::time::MissedTickBehavior::Delay);
                    loop {
                        tokio::select! {
                            biased;
                            _ = cancel.cancelled() => break,
                            _ = ticker.tick() => {
                                if let Err(error) = renew_client.set_timeout(&sandbox_id, renew_timeout).await {
                                    tracing::warn!(sandbox_id = %sandbox_id, %error, "failed to renew e2b sandbox timeout");
                                }
                            }
                        }
                    }
                },
                &runtime,
            );
        }
        renew_tasks.close();

        let setup = prepare_and_start(&client, &sandbox, &config).await;
        let stream = match setup {
            Ok(stream) => stream,
            Err(error) => {
                renew_cancel.cancel();
                renew_tasks.wait().await;
                if created_by_us && config.kill_on_close {
                    let _ = tokio::time::timeout(
                        SANDBOX_KILL_TIMEOUT,
                        client.kill_sandbox(&sandbox.sandbox_id),
                    )
                    .await;
                }
                return Err(error);
            }
        };

        let (channel, channel_handle) = channel_from_process(
            client.clone(),
            sandbox.clone(),
            stream,
            config.limits.clone(),
            config.stderr_sink.clone(),
            &runtime,
        );

        let guard = E2bSandboxGuard {
            client,
            sandbox,
            channel: channel_handle,
            kill_on_close: config.kill_on_close,
            renew_cancel,
            renew_tasks,
            cleaned_up: Arc::new(AtomicBool::new(false)),
        };
        renew_drop_guard.disarm();
        Ok(Self { channel, guard })
    }
}

async fn prepare_and_start(
    client: &E2bClient,
    sandbox: &SandboxInstance,
    config: &E2bLinkConfig,
) -> Result<crate::client::ProcessStream, E2bError> {
    let mut executable_paths = Vec::new();
    let chunk_limit = config.limits.upload_chunk_bytes.max(1);
    for upload in &config.uploads {
        upload_payload(
            client,
            sandbox,
            &upload.remote_path,
            &upload.bytes,
            chunk_limit,
            config.process.user.as_deref(),
            config.limits.request_timeout,
        )
        .await?;
        if upload.executable {
            executable_paths.push(upload.remote_path.clone());
        }
    }
    if !executable_paths.is_empty() {
        let mut args = Vec::with_capacity(executable_paths.len() + 2);
        args.push("+x".to_owned());
        args.push("--".to_owned());
        args.extend(executable_paths);
        let mut chmod_spec = E2bProcessSpec::new("chmod", args);
        chmod_spec.user = config.process.user.clone();
        let output = client
            .run_command(sandbox, &chmod_spec, config.limits.request_timeout)
            .await?;
        if output.exit_code != 0 {
            let stderr = String::from_utf8_lossy(&output.stderr);
            return Err(E2bError::ProcessExited {
                exit_code: output.exit_code,
                status: output.status,
                error: Some(format!("chmod +x failed: {}", stderr.trim())),
            });
        }
    }
    let max_frame_bytes = config
        .limits
        .max_message
        .saturating_mul(2)
        .saturating_add(64 * 1024);
    client
        .start_process(
            sandbox,
            &config.process,
            true,
            config.limits.keepalive_interval_secs,
            config.limits.start_timeout,
            max_frame_bytes,
        )
        .await
}

fn upload_stage_dir(remote_path: &str) -> String {
    let parent = match remote_path.rfind('/') {
        Some(0) => "/",
        Some(pos) => &remote_path[..pos],
        None => ".",
    };
    let seq = UPLOAD_STAGE_SEQ.fetch_add(1, Ordering::Relaxed);
    let nanos = SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map(|duration| duration.as_nanos())
        .unwrap_or(0);
    let pid = std::process::id();
    let prefix = parent.trim_end_matches('/');
    if prefix.is_empty() {
        format!("/.rutis-upload-{pid}-{nanos}-{seq}")
    } else {
        format!("{prefix}/.rutis-upload-{pid}-{nanos}-{seq}")
    }
}

async fn remove_stage_dir(
    client: &E2bClient,
    sandbox: &SandboxInstance,
    stage_dir: &str,
    user: Option<&str>,
) {
    let mut rm_spec = E2bProcessSpec::new("rm", ["-rf", "--", stage_dir]);
    rm_spec.user = user.map(ToOwned::to_owned);
    let _ = tokio::time::timeout(
        STAGE_CLEANUP_TIMEOUT,
        client.run_command(sandbox, &rm_spec, STAGE_CLEANUP_TIMEOUT),
    )
    .await;
}

async fn upload_payload(
    client: &E2bClient,
    sandbox: &SandboxInstance,
    remote_path: &str,
    bytes: &[u8],
    chunk_limit: usize,
    user: Option<&str>,
    timeout: Duration,
) -> Result<(), E2bError> {
    if bytes.len() <= chunk_limit {
        return client.upload_file(sandbox, remote_path, bytes, user).await;
    }
    let stage_dir = upload_stage_dir(remote_path);
    let mut mkdir_spec = E2bProcessSpec::new("mkdir", ["-p", "--", &stage_dir]);
    mkdir_spec.user = user.map(ToOwned::to_owned);
    let mkdir_output = client.run_command(sandbox, &mkdir_spec, timeout).await?;
    if mkdir_output.exit_code != 0 {
        let stderr = String::from_utf8_lossy(&mkdir_output.stderr);
        return Err(E2bError::ProcessExited {
            exit_code: mkdir_output.exit_code,
            status: mkdir_output.status,
            error: Some(format!(
                "failed to create upload staging directory: {}",
                stderr.trim()
            )),
        });
    }

    let mut parts = Vec::new();
    for (idx, chunk) in bytes.chunks(chunk_limit).enumerate() {
        let part_path = format!("{stage_dir}/part-{idx:06}");
        if let Err(error) = client.upload_file(sandbox, &part_path, chunk, user).await {
            remove_stage_dir(client, sandbox, &stage_dir, user).await;
            return Err(error);
        }
        parts.push(part_path);
    }

    let mut args = vec![
        "-c".to_owned(),
        "out=$1; stage=$2; shift 2; cat -- \"$@\" > \"$stage/assembled\" && mv -f -- \"$stage/assembled\" \"$out\"; status=$?; rm -rf -- \"$stage\"; exit \"$status\"".to_owned(),
        "sh".to_owned(),
        remote_path.to_owned(),
        stage_dir.clone(),
    ];
    args.extend(parts);
    let mut spec = E2bProcessSpec::new("/bin/sh", args);
    spec.user = user.map(ToOwned::to_owned);
    let output = match client.run_command(sandbox, &spec, timeout).await {
        Ok(output) => output,
        Err(error) => {
            remove_stage_dir(client, sandbox, &stage_dir, user).await;
            return Err(error);
        }
    };
    if output.exit_code != 0 {
        let stderr = String::from_utf8_lossy(&output.stderr);
        return Err(E2bError::ProcessExited {
            exit_code: output.exit_code,
            status: output.status,
            error: Some(format!(
                "failed to assemble uploaded file: {}",
                stderr.trim()
            )),
        });
    }
    Ok(())
}

#[derive(Clone)]
pub struct E2bLinkHandle {
    state: Arc<Mutex<Option<E2bSandboxGuard>>>,
}

impl E2bLinkHandle {
    pub async fn sandbox_id(&self) -> Option<String> {
        self.state
            .lock()
            .await
            .as_ref()
            .map(|guard| guard.sandbox_id().to_owned())
    }

    pub async fn pid(&self) -> Option<u32> {
        self.state.lock().await.as_ref().map(E2bSandboxGuard::pid)
    }

    pub async fn set_timeout(&self, timeout: Duration) -> Result<(), E2bError> {
        let guard = self
            .state
            .lock()
            .await
            .clone()
            .ok_or_else(|| E2bError::Transport("e2b link is not active".into()))?;
        guard.set_timeout(timeout).await
    }
}

pub struct E2bLinkPlugin {
    config: E2bLinkConfig,
    state: Arc<Mutex<Option<E2bSandboxGuard>>>,
}

impl E2bLinkPlugin {
    pub fn new(config: E2bLinkConfig) -> Result<(Self, E2bLinkHandle), E2bError> {
        config.validate()?;
        let state = Arc::new(Mutex::new(None));
        Ok((
            Self {
                config,
                state: state.clone(),
            },
            E2bLinkHandle { state },
        ))
    }
}

impl DynPlugin for E2bLinkPlugin {
    fn name(&self) -> &str {
        "E2bLink"
    }

    fn apply<'a>(&'a self, ctx: &'a Ctx) -> BoxFuture<'a, rutis::Result<Effect>> {
        Box::pin(async move {
            let connection = E2bConnection::open(self.config.clone())
                .await
                .map_err(|error| rutis::Error::from(ErrorKind::PluginFailed(Box::new(error))))?;
            let guard = connection.guard;
            let options = SessionOptions {
                outbound_limit: self.config.limits.outbound_limit,
                ..SessionOptions::from_environment()
            };
            let session = ctx.plugin(Session::new(connection.channel).options(options));

            if let Err(error) = wait_session_active(&session).await {
                let _ = session.dispose().await;
                guard.close_and_cleanup().await;
                return Err(error);
            }

            *self.state.lock().await = Some(guard.clone());
            let state = self.state.clone();
            let cleanup_guard = guard.clone();
            if let Err(error) = ctx.effect(move || async move {
                *state.lock().await = None;
                cleanup_guard.close_and_cleanup().await;
                Ok(())
            }) {
                *self.state.lock().await = None;
                let _ = session.dispose().await;
                guard.close_and_cleanup().await;
                return Err(error);
            }
            Ok(Effect::Done)
        })
    }
}

async fn wait_session_active(view: &FiberView) -> rutis::Result<()> {
    let mut states = view.watch();
    loop {
        let snapshot = states.borrow_and_update().clone();
        match snapshot.state {
            FiberState::Active => return Ok(()),
            FiberState::Failed => {
                let message = snapshot
                    .error
                    .map(|error| error.to_string())
                    .unwrap_or_else(|| "session failed".to_owned());
                return Err(rutis::Error::from(ErrorKind::PluginFailed(Box::new(
                    std::io::Error::other(message),
                ))));
            }
            FiberState::Disposed => {
                return Err(rutis::Error::from(ErrorKind::PluginFailed(Box::new(
                    std::io::Error::other("session disposed"),
                ))));
            }
            _ => {
                if states.changed().await.is_err() {
                    return Err(rutis::Error::from(ErrorKind::PluginFailed(Box::new(
                        std::io::Error::other("session watch closed"),
                    ))));
                }
            }
        }
    }
}
