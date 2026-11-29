module github.com/arcships/rutis-network/link/tcp

go 1.24

require (
	github.com/arcships/rutis-network/link/lifecycle v0.0.0-20261129233922-36646f5950ea
	github.com/arcships/rutis/go/rutis v0.23.0
)

replace github.com/arcships/rutis-network/link/lifecycle => ../lifecycle
