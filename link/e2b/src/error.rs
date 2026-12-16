use rutis_bridge::ConnectError;

#[derive(Debug, Clone, PartialEq, Eq, thiserror::Error)]
pub enum E2bError {
    #[error("invalid e2b configuration: {0}")]
    InvalidConfig(String),
    #[error("e2b authentication rejected (HTTP {status}): {detail}")]
    AuthRejected { status: u16, detail: String },
    #[error("e2b resource not found ({resource}): {detail}")]
    NotFound { resource: String, detail: String },
    #[error("e2b rate limit exceeded: {detail}")]
    RateLimited { detail: String },
    #[error("e2b HTTP error {status}: {detail}")]
    Http { status: u16, detail: String },
    #[error("e2b transport error: {0}")]
    Transport(String),
    #[error("e2b protocol error: {0}")]
    Protocol(String),
    #[error("remote sandbox process exited (code {exit_code}): {status}")]
    ProcessExited {
        exit_code: i32,
        status: String,
        error: Option<String>,
    },
    #[error("e2b operation timed out: {0}")]
    Timeout(String),
}

impl E2bError {
    pub fn into_connect_error(self) -> ConnectError {
        match self {
            Self::InvalidConfig(reason) => ConnectError::Incompatible { reason },
            Self::AuthRejected { status, detail } => ConnectError::AuthRejected {
                reason: format!("HTTP {status}: {detail}"),
            },
            Self::NotFound { resource, detail } => ConnectError::Retryable {
                reason: format!("{resource} not found: {detail}"),
            },
            Self::RateLimited { detail } => ConnectError::Retryable {
                reason: format!("rate limited: {detail}"),
            },
            Self::Http { status, detail } => ConnectError::Retryable {
                reason: format!("HTTP {status}: {detail}"),
            },
            Self::Transport(reason) | Self::Protocol(reason) | Self::Timeout(reason) => {
                ConnectError::Retryable { reason }
            }
            Self::ProcessExited {
                exit_code,
                status,
                error,
            } => {
                let reason = match error {
                    Some(err) if !err.is_empty() => {
                        format!("process exited with code {exit_code} ({status}): {err}")
                    }
                    _ => format!("process exited with code {exit_code} ({status})"),
                };
                ConnectError::Retryable { reason }
            }
        }
    }
}
