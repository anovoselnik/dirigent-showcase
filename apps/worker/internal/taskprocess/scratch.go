package taskprocess

import (
	"context"
	"os"
)

type scratchKey struct{}

// WithScratch binds temporary provider state to disposable attempt storage.
func WithScratch(ctx context.Context, directory string) context.Context {
	return context.WithValue(ctx, scratchKey{}, directory)
}

func TempDir(ctx context.Context, prefix string) (string, error) {
	directory, _ := ctx.Value(scratchKey{}).(string)
	return os.MkdirTemp(directory, prefix)
}
