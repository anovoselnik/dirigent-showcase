package main

import (
	"context"
	"os"

	"github.com/anovoselnik/dirigent/apps/worker/internal/githubapi"
	"github.com/anovoselnik/dirigent/apps/worker/internal/workerapi"
)

type staticReadTokenSource string

func (source staticReadTokenSource) Token(context.Context) (string, error) {
	return string(source), nil
}
func (staticReadTokenSource) Invalidate(string) {}

func githubReadTokenSource(client *workerapi.Client, projectID int64, repository string) githubapi.ReadTokenSource {
	if token := os.Getenv(githubapi.TokenEnvironmentVariable); token != "" {
		// Explicit development input remains supported; it is never refreshed or persisted.
		return staticReadTokenSource(token)
	}
	return workerapi.NewReadTokenSource(client, projectID, repository)
}
