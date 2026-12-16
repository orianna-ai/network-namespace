package api

import "runtime/debug"

// VersionHeader is the HTTP header a namespace's API answers with its daemon's version in.
const VersionHeader = "Network-Namespace-Version"

// release is the version a release build sets, with -ldflags "-X <package>.release=VERSION".
var release string

// Version is network-namespace's version: the one a release build sets, else the one go install
// records for the main module, else "dev".
func Version() string {
	if release != "" {
		return release
	}

	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" &&
		info.Main.Version != "(devel)" {
		return info.Main.Version
	}

	return "dev"
}
