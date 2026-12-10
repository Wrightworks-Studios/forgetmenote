package sources

import (
	"context"
	"errors"
	"time"

	"github.com/Wrightworks-Studios/forgetmenote-core/sourcefmt"
)

// Bound synchronous compatibility callers and leave time for a response within the server's
// existing two-minute write deadline. Chat's shorter parent deadline still wins.
const ImportTimeout = 110 * time.Second

// PDF conversion, the one local tool the server runs, takes one bounded work
// slot shared by browser, API/MCP, chat and automation callers.
var documentWork = make(chan struct{}, 1)

func extractDocument(ctx context.Context, extension string, data []byte) (string, string, string, error) {
	switch extension {
	case ".pptx", ".odt", ".ods", ".odp":
		return sourcefmt.StructuredText(ctx, extension, data, extractionLimits())
	case ".eml":
		text, err := emailText(ctx, data)
		return text, "ForgetMeNote native MIME v1", "extracted", err
	case ".msg":
		text, err := outlookText(ctx, data)
		return text, "ForgetMeNote native Outlook CFB v1", "extracted", err
	}
	return "", "", "", errors.New("unsupported native source format")
}
