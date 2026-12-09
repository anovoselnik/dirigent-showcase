// Package buildinfo holds release identity injected only by the tagged build.
package buildinfo

var Version = "development"
var Revision = "unknown"

// PublicKey is a base64 DER P-256 public key pinned at build time, never downloaded.
var PublicKey string

const Projection = 1
