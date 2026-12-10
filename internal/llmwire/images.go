package llmwire

import (
	"bytes"
	"encoding/base64"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"strings"
)

// ImagePayloadLimit is OpenAI's documented 512 MiB total image request payload.
const ImagePayloadLimit = 512 << 20

// InlineImage accepts image bytes without imposing pixel or dimension limits.
// Fetching owns network authorization separately from the model transport.
func InlineImage(data []byte) (string, error) {
	if len(data) == 0 || len(data) > ImagePayloadLimit {
		return "", ContractError("image exceeds OpenAI 512 MiB payload limit")
	}
	config, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || config.Width < 1 || config.Height < 1 {
		return "", ContractError("unsupported image")
	}
	return "data:image/" + format + ";base64," + base64.StdEncoding.EncodeToString(data), nil
}

// ValidateImages checks a message's images before it is sent with format: at
// most maxImages canonical inline images (InlineImage) on a user message, for
// a vision-capable Responses or Chat Completions endpoint.
func ValidateImages(format string, m Message, caps Capabilities, maxImages int) error {
	if len(m.Images) == 0 {
		return nil
	}
	if !caps.Images || format == Messages || m.Role != "user" || len(m.Images) > maxImages {
		return ContractError("images require a configured vision connection and a user message")
	}
	payloadBytes := 0
	for _, value := range m.Images {
		payloadBytes += len(value)
		if payloadBytes > ImagePayloadLimit {
			return ContractError("images exceed OpenAI 512 MiB request payload limit")
		}
		head, encoded, ok := strings.Cut(value, ",")
		if !ok || !strings.HasPrefix(head, "data:image/") || !strings.HasSuffix(head, ";base64") || len(encoded) > 1<<30 {
			return ContractError("images must be inline data within OpenAI image URL limits")
		}
		data, err := base64.StdEncoding.Strict().DecodeString(encoded)
		if err != nil {
			return ContractError("invalid inline image")
		}
		canonical, err := InlineImage(data)
		if err != nil {
			return err
		}
		if canonical != value {
			return ContractError("image MIME does not match bytes")
		}
	}
	return nil
}
