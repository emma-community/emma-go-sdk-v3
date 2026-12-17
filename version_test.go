package emma

import (
	"runtime/debug"
	"strings"
	"testing"
)

func TestVersionFrom(t *testing.T) {
	tests := []struct {
		name string
		info *debug.BuildInfo
		want string
	}{
		{
			name: "main module with a version",
			info: &debug.BuildInfo{Main: debug.Module{Path: modulePath, Version: "v0.1.0"}},
			want: "v0.1.0",
		},
		{
			name: "main module without a version",
			info: &debug.BuildInfo{Main: debug.Module{Path: modulePath}},
			want: develVersion,
		},
		{
			name: "dependency of another binary",
			info: &debug.BuildInfo{
				Main: debug.Module{Path: "example.com/app"},
				Deps: []*debug.Module{
					{Path: "example.com/other", Version: "v9.9.9"},
					{Path: modulePath, Version: "v0.2.3"},
				},
			},
			want: "v0.2.3",
		},
		{
			name: "replaced dependency reports the replacement version",
			info: &debug.BuildInfo{
				Main: debug.Module{Path: "example.com/app"},
				Deps: []*debug.Module{{
					Path: modulePath, Version: "v0.2.3",
					Replace: &debug.Module{Path: "../emma-go-sdk-v3", Version: ""},
				}},
			},
			want: develVersion,
		},
		{
			name: "not linked in",
			info: &debug.BuildInfo{Main: debug.Module{Path: "example.com/app"}},
			want: develVersion,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := versionFrom(tt.info); got != tt.want {
				t.Errorf("versionFrom() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestUserAgent(t *testing.T) {
	ua := UserAgent()
	if !strings.HasPrefix(ua, "emma-go-sdk-v3/") {
		t.Fatalf("UserAgent() = %q, want prefix %q", ua, "emma-go-sdk-v3/")
	}
	if strings.TrimPrefix(ua, "emma-go-sdk-v3/") != Version() {
		t.Errorf("UserAgent() = %q does not carry Version() = %q", ua, Version())
	}
}
