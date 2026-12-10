package sources

import (
	"forgetmenote/internal/integrations"
	"forgetmenote/internal/workspace"
	"github.com/Wrightworks-Studios/forgetmenote-core/notefmt"
)

// formatIntegration names the optional integration that extracts a format,
// or nothing for the formats every build extracts.
func formatIntegration(format notefmt.SourceFormat) string {
	if format.Extensions[0] == ".msg" {
		return "outlook"
	}
	return ""
}

func formatIncluded(format notefmt.SourceFormat) error {
	if name := formatIntegration(format); name != "" {
		if err := integrations.Check(name); err != nil {
			return rejection(err.Error())
		}
	}
	return nil
}

// Formats are the source formats this build imports, each with the largest
// original it accepts: the shared catalog, which still describes stored
// originals of every format, less those whose optional extractor the build
// leaves out.
func Formats() []notefmt.SourceFormat {
	var out []notefmt.SourceFormat
	for _, format := range notefmt.SourceFormats() {
		if formatIncluded(format) != nil {
			continue
		}
		format.MaxBytes = workspace.MaxSourceBytes()
		out = append(out, format)
	}
	return out
}
