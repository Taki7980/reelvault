package version

// Version is the semantic version of ReelVault (without a leading "v").
// Release builds override it via:
//
//	-ldflags "-X github.com/Taki7980/reelvault/internal/version.Version=X.Y.Z"
var Version = "1.1.1"
