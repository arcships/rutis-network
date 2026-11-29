module github.com/arcships/rutis-network/link/cloudflared

go 1.24

require github.com/arcships/rutis/go/rutis v0.23.0

require (
	github.com/arcships/rutis-network/link/lifecycle v0.0.0-20261129233922-36646f5950ea
	github.com/gorilla/websocket v1.5.3
)

replace github.com/arcships/rutis-network/link/lifecycle => ../lifecycle
