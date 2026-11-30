module github.com/arcships/rutis-network/link/tcp

go 1.24

require (
	github.com/arcships/rutis-network/link/lifecycle v0.0.0-20261130001334-9cf417d2e4d2
	github.com/arcships/rutis/go/rutis v0.23.0
)

replace github.com/arcships/rutis-network/link/lifecycle => ../lifecycle
