use std::collections::VecDeque;
use std::sync::{Arc, Condvar, Mutex, PoisonError};
use std::time::Duration;

use rutis_bridge::channel::{Channel, ChannelError, Close, Closer, Receiver, Sender};
use tokio::sync::Notify;
use tokio_util::sync::CancellationToken;
use tokio_util::task::TaskTracker;

use crate::client::{E2bClient, ProcessEvent, ProcessStream, SandboxInstance};
use crate::config::{E2bLinkLimits, StderrSink};

const REMOTE_CLEANUP_TIMEOUT: Duration = Duration::from_secs(5);

#[derive(Clone)]
enum Ending {
    Finished,
    Failed(String),
    Rejected(String),
}

impl Ending {
    fn into_recv_result(self) -> Result<Option<Vec<u8>>, ChannelError> {
        match self {
            Self::Finished => Ok(None),
            Self::Failed(reason) => Err(ChannelError::Closed { reason }),
            Self::Rejected(reason) => Err(ChannelError::Rejected { reason }),
        }
    }

    fn into_send_error(self) -> ChannelError {
        match self {
            Self::Finished => ChannelError::Closed {
                reason: "the channel ended".into(),
            },
            Self::Failed(reason) => ChannelError::Closed { reason },
            Self::Rejected(reason) => ChannelError::Rejected { reason },
        }
    }
}

struct PipeState {
    queue: VecDeque<Vec<u8>>,
    ending: Option<Ending>,
}

struct BoundedPipe {
    capacity: usize,
    state: Mutex<PipeState>,
    sync_wake: Condvar,
    async_wake: Notify,
}

impl BoundedPipe {
    fn new(capacity: usize) -> Self {
        Self {
            capacity: capacity.max(1),
            state: Mutex::new(PipeState {
                queue: VecDeque::new(),
                ending: None,
            }),
            sync_wake: Condvar::new(),
            async_wake: Notify::new(),
        }
    }

    fn push_blocking(&self, message: Vec<u8>) -> Result<(), ChannelError> {
        let mut state = self.state.lock().unwrap_or_else(PoisonError::into_inner);
        loop {
            if let Some(ending) = state.ending.clone() {
                return Err(ending.into_send_error());
            }
            if state.queue.len() < self.capacity {
                state.queue.push_back(message);
                self.async_wake.notify_waiters();
                return Ok(());
            }
            state = self
                .sync_wake
                .wait(state)
                .unwrap_or_else(PoisonError::into_inner);
        }
    }

    async fn pop_async(&self) -> Option<Vec<u8>> {
        loop {
            let notified = self.async_wake.notified();
            {
                let mut state = self.state.lock().unwrap_or_else(PoisonError::into_inner);
                if let Some(message) = state.queue.pop_front() {
                    self.sync_wake.notify_all();
                    return Some(message);
                }
                if state.ending.is_some() {
                    return None;
                }
            }
            notified.await;
        }
    }

    async fn push_async(&self, message: Vec<u8>) -> bool {
        loop {
            let notified = self.async_wake.notified();
            {
                let mut state = self.state.lock().unwrap_or_else(PoisonError::into_inner);
                if state.ending.is_some() {
                    return false;
                }
                if state.queue.len() < self.capacity {
                    state.queue.push_back(message);
                    self.sync_wake.notify_all();
                    return true;
                }
            }
            notified.await;
        }
    }

    fn pop_blocking(&self) -> Result<Option<Vec<u8>>, ChannelError> {
        let mut state = self.state.lock().unwrap_or_else(PoisonError::into_inner);
        loop {
            if let Some(message) = state.queue.pop_front() {
                self.async_wake.notify_waiters();
                return Ok(Some(message));
            }
            if let Some(ending) = state.ending.clone() {
                return ending.into_recv_result();
            }
            state = self
                .sync_wake
                .wait(state)
                .unwrap_or_else(PoisonError::into_inner);
        }
    }

    fn close(&self, ending: Ending) {
        let mut state = self.state.lock().unwrap_or_else(PoisonError::into_inner);
        state.ending.get_or_insert(ending);
        self.sync_wake.notify_all();
        self.async_wake.notify_waiters();
    }
}

struct SharedChannel {
    outgoing: BoundedPipe,
    incoming: BoundedPipe,
    cancel: CancellationToken,
    max_message: usize,
}

impl SharedChannel {
    fn close_both(&self, ending: Ending) {
        self.outgoing.close(ending.clone());
        self.incoming.close(ending);
        self.cancel.cancel();
    }
}

struct E2bSender {
    shared: Arc<SharedChannel>,
}

impl Sender for E2bSender {
    fn send(&mut self, message: &[u8]) -> Result<(), ChannelError> {
        if message.len() > self.shared.max_message {
            let reason = format!(
                "message of {} bytes exceeds the limit of {}",
                message.len(),
                self.shared.max_message
            );
            self.shared.close_both(Ending::Failed(reason.clone()));
            return Err(ChannelError::Closed { reason });
        }
        if message.contains(&b'\n') {
            let reason = "message contains a raw newline".to_owned();
            self.shared.close_both(Ending::Failed(reason.clone()));
            return Err(ChannelError::Closed { reason });
        }
        self.shared.outgoing.push_blocking(message.to_vec())
    }

    fn max_message(&self) -> Option<usize> {
        Some(self.shared.max_message)
    }
}

struct E2bReceiver {
    shared: Arc<SharedChannel>,
}

impl Receiver for E2bReceiver {
    fn recv(&mut self) -> Result<Option<Vec<u8>>, ChannelError> {
        self.shared.incoming.pop_blocking()
    }
}

struct E2bCloser {
    shared: Arc<SharedChannel>,
}

impl Closer for E2bCloser {
    fn close(&self, why: Close) {
        let ending = match why {
            Close::Done => Ending::Failed("closed locally".into()),
            Close::Replaced => Ending::Failed("replaced by a new connection".into()),
            Close::Rejected(reason) => Ending::Rejected(reason),
        };
        self.shared.close_both(ending);
    }
}

#[derive(Clone)]
pub struct E2bChannelHandle {
    closer: Arc<dyn Closer>,
    tasks: TaskTracker,
    pid: u32,
}

impl E2bChannelHandle {
    pub fn pid(&self) -> u32 {
        self.pid
    }

    pub fn close(&self, why: Close) {
        self.closer.close(why);
    }

    pub async fn wait_closed(&self) {
        self.tasks.close();
        self.tasks.wait().await;
    }
}

pub fn channel_from_process(
    client: E2bClient,
    sandbox: SandboxInstance,
    stream: ProcessStream,
    limits: E2bLinkLimits,
    stderr_sink: Option<StderrSink>,
    runtime: &tokio::runtime::Handle,
) -> (Channel, E2bChannelHandle) {
    let pid = stream.pid();
    let shared = Arc::new(SharedChannel {
        outgoing: BoundedPipe::new(limits.channel_buffer),
        incoming: BoundedPipe::new(limits.channel_buffer),
        cancel: CancellationToken::new(),
        max_message: limits.max_message,
    });
    let tasks = TaskTracker::new();
    let driver_shared = shared.clone();
    tasks.spawn_on(
        async move {
            drive_process_channel(
                client,
                sandbox,
                stream,
                driver_shared,
                limits.stdin_chunk_bytes,
                stderr_sink,
            )
            .await;
        },
        runtime,
    );
    tasks.close();

    let closer: Arc<dyn Closer> = Arc::new(E2bCloser {
        shared: shared.clone(),
    });
    let channel = Channel {
        sender: Box::new(E2bSender {
            shared: shared.clone(),
        }),
        receiver: Box::new(E2bReceiver { shared }),
        closer: closer.clone(),
    };
    let handle = E2bChannelHandle { closer, tasks, pid };
    (channel, handle)
}

async fn drive_process_channel(
    client: E2bClient,
    sandbox: SandboxInstance,
    mut stream: ProcessStream,
    shared: Arc<SharedChannel>,
    stdin_chunk_bytes: usize,
    stderr_sink: Option<StderrSink>,
) {
    let pid = stream.pid();
    let outbound_shared = shared.clone();
    let outbound_client = client.clone();
    let outbound_sandbox = sandbox.clone();
    let outbound = tokio::spawn(async move {
        pump_outbound(
            outbound_client,
            outbound_sandbox,
            pid,
            outbound_shared,
            stdin_chunk_bytes,
        )
        .await;
    });

    let remote_exited = pump_inbound(&mut stream, &shared, stderr_sink.as_ref()).await;
    let _ = outbound.await;

    if !remote_exited {
        let cleanup = async {
            if sandbox.supports_close_stdin() {
                let _ = client.close_stdin(&sandbox, pid).await;
            }
            let _ = client.kill_process(&sandbox, pid).await;
        };
        let _ = tokio::time::timeout(REMOTE_CLEANUP_TIMEOUT, cleanup).await;
    }
}

async fn pump_outbound(
    client: E2bClient,
    sandbox: SandboxInstance,
    pid: u32,
    shared: Arc<SharedChannel>,
    stdin_chunk_bytes: usize,
) {
    let chunk_size = stdin_chunk_bytes.max(1);
    loop {
        let message = tokio::select! {
            biased;
            _ = shared.cancel.cancelled() => return,
            message = shared.outgoing.pop_async() => match message {
                Some(message) => message,
                None => return,
            },
        };
        let mut framed = Vec::with_capacity(message.len() + 1);
        framed.extend_from_slice(&message);
        framed.push(b'\n');

        for chunk in framed.chunks(chunk_size) {
            let sent = tokio::select! {
                biased;
                _ = shared.cancel.cancelled() => return,
                result = client.send_stdin(&sandbox, pid, chunk) => result,
            };
            if let Err(error) = sent {
                shared.close_both(Ending::Failed(format!("send_stdin failed: {error}")));
                return;
            }
        }
    }
}

async fn pump_inbound(
    stream: &mut ProcessStream,
    shared: &SharedChannel,
    stderr_sink: Option<&StderrSink>,
) -> bool {
    let mut pending = Vec::new();
    let max_message = shared.max_message;

    loop {
        let next = tokio::select! {
            biased;
            _ = shared.cancel.cancelled() => return false,
            event = stream.next_event() => event,
        };
        match next {
            Ok(Some(ProcessEvent::Stdout(bytes))) => {
                if let Err(reason) =
                    split_lines_into_pipe(&bytes, &mut pending, max_message, shared).await
                {
                    shared.close_both(Ending::Failed(reason));
                    return false;
                }
                if shared.cancel.is_cancelled() {
                    return false;
                }
            }
            Ok(Some(ProcessEvent::Stderr(bytes))) => {
                if let Some(sink) = stderr_sink {
                    sink(&bytes);
                } else if !bytes.is_empty() {
                    let text = String::from_utf8_lossy(&bytes);
                    tracing::debug!(pid = stream.pid(), stderr = %text.trim_end(), "e2b remote stderr");
                }
            }
            Ok(Some(ProcessEvent::Keepalive | ProcessEvent::Start { .. })) => {}
            Ok(Some(ProcessEvent::End {
                exit_code,
                status,
                error,
                ..
            })) => {
                let ending = if !pending.is_empty() {
                    Ending::Failed("stream ended inside a message".into())
                } else if exit_code == 0 {
                    Ending::Finished
                } else {
                    let detail = match error {
                        Some(err) if !err.is_empty() => {
                            format!("remote process exited with code {exit_code} ({status}): {err}")
                        }
                        _ => format!("remote process exited with code {exit_code} ({status})"),
                    };
                    Ending::Failed(detail)
                };
                shared.close_both(ending);
                return true;
            }
            Ok(None) => {
                let reason = if !pending.is_empty() {
                    "stream ended inside a message"
                } else {
                    "process stream ended without an end event"
                };
                shared.close_both(Ending::Failed(reason.into()));
                return false;
            }
            Err(error) => {
                shared.close_both(Ending::Failed(format!("process stream failed: {error}")));
                return false;
            }
        }
    }
}

async fn split_lines_into_pipe(
    mut slice: &[u8],
    pending: &mut Vec<u8>,
    max_message: usize,
    shared: &SharedChannel,
) -> Result<(), String> {
    while !slice.is_empty() {
        if let Some(newline_pos) = slice.iter().position(|&byte| byte == b'\n') {
            let segment = &slice[..newline_pos];
            if pending.len() + segment.len() > max_message {
                return Err(format!(
                    "received a message over the limit of {max_message} bytes"
                ));
            }
            let message = if pending.is_empty() {
                segment.to_vec()
            } else {
                pending.extend_from_slice(segment);
                std::mem::take(pending)
            };
            slice = &slice[newline_pos + 1..];
            let pushed = tokio::select! {
                biased;
                _ = shared.cancel.cancelled() => return Ok(()),
                pushed = shared.incoming.push_async(message) => pushed,
            };
            if !pushed {
                return Ok(());
            }
        } else {
            if pending.len() + slice.len() > max_message {
                return Err(format!(
                    "received a message over the limit of {max_message} bytes"
                ));
            }
            pending.extend_from_slice(slice);
            break;
        }
    }
    Ok(())
}
