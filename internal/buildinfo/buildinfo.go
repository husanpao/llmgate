// Package buildinfo exposes the version reported by GET /api/version. The
// version string matches the reference release so clients that compare versions
// keep working; Commit is overridden at build time (-X).
package buildinfo

// Version is the compatibility version of the gateway.
var Version = "1.7.4"

// Commit is the build commit, "dev" for local builds.
var Commit = "dev"
