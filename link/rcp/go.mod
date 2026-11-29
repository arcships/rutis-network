module github.com/arcships/rutis-network/link/rcp

go 1.26.0

require (
	github.com/arcships/rutis-network/link/tcp v0.1.0
	github.com/arcships/rutis/go/rutis v0.23.0
	github.com/flynn/noise v1.1.0
	github.com/gorilla/websocket v1.5.3
)

require (
	github.com/arcships/rutis-network/link/lifecycle v0.0.0-20261129233922-36646f5950ea
	golang.org/x/crypto v0.59.0 // indirect
	golang.org/x/sys v0.50.0 // indirect
)

replace github.com/arcships/rutis-network/link/lifecycle => ../lifecycle
