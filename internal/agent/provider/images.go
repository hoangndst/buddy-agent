package provider

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/openai/openai-go"
)

// MaxImageBytes caps image attachment size at 10 MiB.
const MaxImageBytes = 10 << 20

var allowedImageMIMEs = map[string]bool{
	"image/png":  true,
	"image/jpeg": true,
	"image/webp": true,
	"image/gif":  true,
}

// ImagePart holds a base64-encoded image attachment for multimodal LLM requests.
type ImagePart struct {
	MIMEType   string `json:"mime_type"`
	Base64Data string `json:"base64_data"`
	Filename   string `json:"filename,omitempty"`
}

// DataURI formats the image attachment as a base64 data URI.
func (p ImagePart) DataURI() string {
	return fmt.Sprintf("data:%s;base64,%s", p.MIMEType, p.Base64Data)
}

// LoadImageAttachment reads an image file confined inside workspace using os.OpenRoot,
// validates its size (<= MaxImageBytes) and detected MIME type, and returns a base64 ImagePart.
func LoadImageAttachment(workspace, relPath string) (ImagePart, error) {
	if strings.TrimSpace(workspace) == "" {
		return ImagePart{}, errors.New("workspace directory cannot be empty")
	}
	trimmed := strings.TrimSpace(relPath)
	if trimmed == "" {
		return ImagePart{}, errors.New("image path cannot be empty")
	}
	if filepath.IsAbs(trimmed) {
		return ImagePart{}, fmt.Errorf("image path %q must be relative to workspace", relPath)
	}
	cleanRel := filepath.Clean(trimmed)
	if cleanRel == "." || cleanRel == ".." || strings.HasPrefix(cleanRel, ".."+string(filepath.Separator)) {
		return ImagePart{}, fmt.Errorf("image path %q escapes workspace", relPath)
	}

	root, err := os.OpenRoot(workspace)
	if err != nil {
		return ImagePart{}, fmt.Errorf("open workspace root: %w", err)
	}
	defer func() { _ = root.Close() }()

	f, err := root.Open(cleanRel)
	if err != nil {
		return ImagePart{}, fmt.Errorf("open image %q: %w", relPath, err)
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return ImagePart{}, fmt.Errorf("stat image %q: %w", relPath, err)
	}
	if !info.Mode().IsRegular() {
		return ImagePart{}, fmt.Errorf("image path %q is not a regular file", relPath)
	}
	if info.Size() > MaxImageBytes {
		return ImagePart{}, fmt.Errorf("image %q exceeds maximum size of %d bytes (got %d)", relPath, MaxImageBytes, info.Size())
	}

	data, err := io.ReadAll(io.LimitReader(f, MaxImageBytes+1))
	if err != nil {
		return ImagePart{}, fmt.Errorf("read image %q: %w", relPath, err)
	}
	if len(data) == 0 {
		return ImagePart{}, fmt.Errorf("image %q is empty", relPath)
	}
	if len(data) > MaxImageBytes {
		return ImagePart{}, fmt.Errorf("image %q exceeds maximum size of %d bytes", relPath, MaxImageBytes)
	}

	mimeType := http.DetectContentType(data)
	if semi := strings.IndexByte(mimeType, ';'); semi != -1 {
		mimeType = strings.TrimSpace(mimeType[:semi])
	}
	if !allowedImageMIMEs[mimeType] {
		return ImagePart{}, fmt.Errorf("unsupported image MIME type %q for %q (allowed: image/png, image/jpeg, image/webp, image/gif)", mimeType, relPath)
	}

	return ImagePart{
		MIMEType:   mimeType,
		Base64Data: base64.StdEncoding.EncodeToString(data),
		Filename:   filepath.Base(cleanRel),
	}, nil
}

// parseImageDataURI parses a "data:<mime>;base64,<data>" URI into an ImagePart.
func parseImageDataURI(uri string) (ImagePart, bool) {
	if !strings.HasPrefix(uri, "data:") {
		return ImagePart{}, false
	}
	rest := strings.TrimPrefix(uri, "data:")
	header, data, ok := strings.Cut(rest, ",")
	if !ok || data == "" {
		return ImagePart{}, false
	}
	mimeType, isBase64 := strings.CutSuffix(header, ";base64")
	if !isBase64 || mimeType == "" {
		return ImagePart{}, false
	}
	return ImagePart{
		MIMEType:   mimeType,
		Base64Data: data,
	}, true
}

// attachImagesToLastUserMessage returns a shallow copy of msgs with images appended
// as multimodal image_url content parts to the most recent user message.
func attachImagesToLastUserMessage(msgs []openai.ChatCompletionMessageParamUnion, images []ImagePart) []openai.ChatCompletionMessageParamUnion {
	if len(images) == 0 {
		return msgs
	}
	out := make([]openai.ChatCompletionMessageParamUnion, len(msgs))
	copy(out, msgs)

	buildImageParts := func() []openai.ChatCompletionContentPartUnionParam {
		parts := make([]openai.ChatCompletionContentPartUnionParam, 0, len(images))
		for _, img := range images {
			if img.Base64Data == "" || img.MIMEType == "" {
				continue
			}
			parts = append(parts, openai.ImageContentPart(openai.ChatCompletionContentPartImageImageURLParam{
				URL: img.DataURI(),
			}))
		}
		return parts
	}

	imgParts := buildImageParts()
	if len(imgParts) == 0 {
		return msgs
	}

	for i := len(out) - 1; i >= 0; i-- {
		if out[i].OfUser == nil {
			continue
		}
		var parts []openai.ChatCompletionContentPartUnionParam
		if out[i].OfUser.Content.OfString.Valid() {
			parts = append(parts, openai.TextContentPart(out[i].OfUser.Content.OfString.Value))
		} else if len(out[i].OfUser.Content.OfArrayOfContentParts) > 0 {
			parts = append(parts, out[i].OfUser.Content.OfArrayOfContentParts...)
		}
		parts = append(parts, imgParts...)
		userCopy := *out[i].OfUser
		userCopy.Content = openai.ChatCompletionUserMessageParamContentUnion{
			OfArrayOfContentParts: parts,
		}
		out[i] = openai.ChatCompletionMessageParamUnion{OfUser: &userCopy}
		return out
	}

	return append(out, openai.ChatCompletionMessageParamUnion{
		OfUser: &openai.ChatCompletionUserMessageParam{
			Content: openai.ChatCompletionUserMessageParamContentUnion{
				OfArrayOfContentParts: imgParts,
			},
		},
	})
}
