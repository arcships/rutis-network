module github.com/arcships/rutis-network/link/cloudflared

go 1.24

require github.com/arcships/rutis/go/rutis v0.23.0

require (
	github.com/arcships/rutis-network/link/lifecycle v0.0.0-20261129231846-5f392e2a4a03
	github.com/gorilla/websocket v1.5.3
)

replace github.com/arcships/rutis-network/link/lifecycle => ../lifecycle
