# Native Go worker

The Go executable is the project's single workflow owner: it selects issues and
PR care from current GitHub facts, runs one task at a time in disposable
workspaces, verifies changes, performs every controller-owned GitHub write and
serves the attachable command center. Rails owns execution ownership, durable
tasks and attempts, project policy, browser administration and integrations. Raw
output stays local.

For development, use the Go version in `go.mod`:

```sh
go test ./...
go vet ./...
go build -o /tmp/dirigent ./cmd/dirigent
```

The Go client and Rails coordinator use the same [OpenAPI contract](../../contracts/worker/v1/openapi.yaml).
