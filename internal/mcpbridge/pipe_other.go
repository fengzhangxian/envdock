//go:build !windows && !darwin

package mcpbridge

import (
	"context"
	"encoding/json"
	"errors"
	"io"
)

var errUnsupported = errors.New("EnvDock MCP named pipes require Windows")

// Endpoint is unsupported outside Windows.
func Endpoint(root string) (string, error) { return "", errUnsupported }

// Serve is unsupported outside Windows.
func Serve(ctx context.Context, endpoint string, tools []Tool, call func(context.Context, string, json.RawMessage) (any, error)) error {
	return errUnsupported
}

// Proxy is unsupported outside Windows.
func Proxy(ctx context.Context, endpoint string, in io.Reader, out io.Writer) error {
	return errUnsupported
}
