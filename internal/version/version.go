package version

import (
	"fmt"
	"runtime"
	"runtime/debug"
)

const (
	SchemaVersion = 1
	MetricVersion = 1
	BaselineV1    = 1
	BaselineV2    = 2
)

// Version is replaced at build time through -ldflags -X.
var Version = "dev"

type Info struct {
	Tool          string `json:"tool"`
	Version       string `json:"version"`
	SchemaVersion int    `json:"schemaVersion"`
	MetricVersion int    `json:"metricVersion"`
	GoVersion     string `json:"goVersion"`
	OS            string `json:"os"`
	Arch          string `json:"arch"`
	VCSRevision   string `json:"vcsRevision,omitempty"`
	VCSModified   bool   `json:"vcsModified,omitempty"`
}

func ForTool(tool string) Info {
	info := Info{
		Tool:          tool,
		Version:       Version,
		SchemaVersion: SchemaVersion,
		MetricVersion: MetricVersion,
		GoVersion:     runtime.Version(),
		OS:            runtime.GOOS,
		Arch:          runtime.GOARCH,
	}
	if build, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range build.Settings {
			switch setting.Key {
			case "vcs.revision":
				info.VCSRevision = setting.Value
			case "vcs.modified":
				info.VCSModified = setting.Value == "true"
			}
		}
	}
	return info
}

func (i Info) String() string {
	return fmt.Sprintf("%s %s (%s/%s, schema=%d, metric=%d)", i.Tool, i.Version, i.OS, i.Arch, i.SchemaVersion, i.MetricVersion)
}
