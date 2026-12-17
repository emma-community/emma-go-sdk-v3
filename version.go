package emma

import "runtime/debug"

// modulePath is this module's import path, used to find its version in the
// build information of a binary that depends on it.
const modulePath = "github.com/emma-community/emma-go-sdk-v3"

// develVersion is reported when the module version is not recorded, as in a
// test binary or a build inside this repository.
const develVersion = "(devel)"

// Version reports the version of this module linked into the running binary,
// for example "v0.1.0", or "(devel)" when the build does not record it.
func Version() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return develVersion
	}
	return versionFrom(info)
}

func versionFrom(info *debug.BuildInfo) string {
	if info.Main.Path == modulePath {
		return orDevel(info.Main.Version)
	}
	for _, dep := range info.Deps {
		if dep.Path != modulePath {
			continue
		}
		if dep.Replace != nil {
			return orDevel(dep.Replace.Version)
		}
		return orDevel(dep.Version)
	}
	return develVersion
}

func orDevel(v string) string {
	if v == "" {
		return develVersion
	}
	return v
}

// UserAgent is the User-Agent this SDK sends, "emma-go-sdk-v3/<version>".
func UserAgent() string {
	return "emma-go-sdk-v3/" + Version()
}
