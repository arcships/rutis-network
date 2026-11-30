module github.com/arcships/rutis-network/link/websocket

go 1.26.0

require (
	github.com/arcships/rutis-network/link/lifecycle v0.0.0-20261130001334-9cf417d2e4d2
	github.com/arcships/rutis-network/link/tcp v0.1.0
	github.com/arcships/rutis/go/rutis v0.23.0
	github.com/gorilla/websocket v1.5.3
)

replace github.com/arcships/rutis-network/link/lifecycle => ../lifecycle
