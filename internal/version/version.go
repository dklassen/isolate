// Package version holds the single source of the tool's version string.
package version

// Version is the single source of the tool's version; `isolate version`
// prints it and container's ImageRef (internal/container) derives its tag
// from it.
const Version = "0.1.0"
