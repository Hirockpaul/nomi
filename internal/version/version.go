// Package version holds build-time version information.
package version

// Version is overridden at build time with -ldflags "-X nomi/internal/version.Version=...".
var Version = "0.0.1-dev"
