module github.com/arcships/rutis-network/link/tcp

go 1.24

require (
	github.com/arcships/rutis-network/link/lifecycle v0.0.0-20261129231846-5f392e2a4a03
	github.com/arcships/rutis/go/rutis v0.23.0
)

replace github.com/arcships/rutis-network/link/lifecycle => ../lifecycle
