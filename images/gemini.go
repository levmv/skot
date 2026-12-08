package images

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/levmv/skot/internal/modelhttp"
	"github.com/levmv/skot/model"
)

type geminiBlob struct {
	MIMEType string `json:"mimeType"`
	Data     []byte `json:"data"`
}

type geminiInputPart struct {
	Text       string      `json:"text,omitempty"`
	InlineData *geminiBlob `json:"inlineData,omitzero"`
}

type geminiImageConfig struct {
	AspectRatio string `json:"aspectRatio,omitempty"`
	ImageSize   string `json:"imageSize,omitempty"`
}

type geminiInputContent struct {
	Role  string            `json:"role"`
	Parts []geminiInputPart `json:"parts"`
}

type geminiGenerateRequest struct {
	Contents         []geminiInputContent `json:"contents"`
	GenerationConfig struct {
		ResponseModalities []string          `json:"responseModalities"`
		ImageConfig        geminiImageConfig `json:"imageConfig,omitzero"`
	} `json:"generationConfig"`
}

func geminiRequest(request Request, mediaTypes []string) geminiGenerateRequest {
	parts := make([]geminiInputPart, 1, 1+len(request.References))
	parts[0].Text = request.Prompt
	for i, ref := range request.References {
		parts = append(parts, geminiInputPart{InlineData: &geminiBlob{MIMEType: mediaTypes[i], Data: ref.Data}})
	}
	var wire geminiGenerateRequest
	wire.Contents = []geminiInputContent{{Role: "user", Parts: parts}}
	wire.GenerationConfig.ResponseModalities = []string{"TEXT", "IMAGE"}
	wire.GenerationConfig.ImageConfig = geminiImageConfig{AspectRatio: request.AspectRatio, ImageSize: request.Resolution}
	return wire
}

type geminiOutputPart struct {
	Thought    bool `json:"thought"`
	InlineData *struct {
		MIMEType string        `json:"mimeType"`
		Data     field[[]byte] `json:"data"`
	} `json:"inlineData"`
	FileData *struct {
		MIMEType string `json:"mimeType"`
		URI      string `json:"fileUri"`
	} `json:"fileData"`
}

type geminiCandidate struct {
	Content struct {
		Parts []field[geminiOutputPart] `json:"parts"`
	} `json:"content"`
	FinishReason string `json:"finishReason"`
}

func (parser responseParser) readGemini(body []byte, header http.Header) error {
	var payload struct {
		modelhttp.GeminiResponseFields
		Candidates field[[]field[geminiCandidate]] `json:"candidates"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return fmt.Errorf("decode %s image response: %w", parser.client.provider, err)
	}
	provider := parser.client.provider
	usageErr := payload.ObserveUsage(parser.usage, "", true)
	if usageErr != nil {
		usageErr = fmt.Errorf("%s image usage: %w", provider, usageErr)
	}
	providerErr := payload.ProviderError(provider, parser.client.model, modelhttp.ParseRetryAfter(header.Get("Retry-After"), time.Now()))
	errs := []error{providerErr, usageErr}
	if reason := payload.PromptFeedback.BlockReason; reason != "" && reason != "BLOCK_REASON_UNSPECIFIED" {
		return errors.Join(providerErr, usageErr, &model.ProviderError{
			Cause: model.MarkProviderFailure(fmt.Errorf("%s blocked the image prompt: %s", provider, reason)),
			Kind:  model.ProviderErrorRequest, Code: strings.ToLower(reason),
		})
	}
	if payload.Candidates.err != nil {
		errs = append(errs, fmt.Errorf("%s image candidates: %w", provider, payload.Candidates.err))
	}
	for i, candidate := range payload.Candidates.value {
		if candidate.err != nil {
			errs = append(errs, fmt.Errorf("%s candidate %d: %w", provider, i, candidate.err))
			continue
		}
		// A complete, non-streaming JSON response may omit optional metadata or
		// emit proto3's default unspecified enum. Do not expose content of a
		// blocked or otherwise failed candidate.
		if reason := candidate.value.FinishReason; reason != "" && reason != "FINISH_REASON_UNSPECIFIED" && reason != "STOP" {
			stop, err := modelhttp.GeminiFinishReason(provider, reason)
			if err == nil {
				failure := &model.ProviderError{
					Cause: model.MarkProviderFailure(fmt.Errorf("%s image candidate %d ended with %s", provider, i, reason)),
					Code:  strings.ToLower(reason),
				}
				if stop == "content_filter" {
					failure.Kind = model.ProviderErrorRequest
				}
				err = failure
			} else if pe, ok := errors.AsType[*model.ProviderError](err); ok {
				normalized := *pe
				normalized.Code = strings.ToLower(normalized.Code)
				if reason == "NO_IMAGE" {
					normalized.Cause = model.MarkProviderFailure(fmt.Errorf("%s: %w", provider, ErrNoImage))
				}
				err = &normalized
			}
			errs = append(errs, err)
			continue
		}
		for j, part := range candidate.value.Content.Parts {
			var artifact Artifact
			err := part.err
			if err == nil {
				artifact, err = part.value.artifact()
			}
			if err != nil {
				errs = append(errs, fmt.Errorf("%s candidate %d part %d: %w", provider, i, j, err))
			} else if artifact.Image != nil || artifact.Remote != nil {
				parser.result.Artifacts = append(parser.result.Artifacts, artifact)
			}
		}
	}
	return parser.finish(errs)
}

// Text, thoughts (including interim images), and other modalities are not
// final image artifacts. Missing or generic binary MIME types are allowed on
// the wire so gateways serving untyped images still produce artifacts.
func (part geminiOutputPart) artifact() (Artifact, error) {
	if part.Thought {
		return Artifact{}, nil
	}
	if part.InlineData != nil && part.FileData != nil {
		return Artifact{}, errors.New("image part contains both inlineData and fileData")
	}
	if blob := part.InlineData; blob != nil && isImageOrUntypedMIME(blob.MIMEType) {
		if blob.Data.err != nil {
			return Artifact{}, blob.Data.err
		}
		if len(blob.Data.value) == 0 {
			return Artifact{}, errors.New("inline image has no data")
		}
		image := imageFromBytes(blob.Data.value, blob.MIMEType)
		return Artifact{Image: &image}, nil
	}
	if file := part.FileData; file != nil && isImageOrUntypedMIME(file.MIMEType) {
		return remoteArtifact(file.URI, file.MIMEType)
	}
	return Artifact{}, nil
}

func isImageOrUntypedMIME(raw string) bool {
	if strings.TrimSpace(raw) == "" {
		return true
	}
	mediaType, _, err := mime.ParseMediaType(raw)
	if err != nil {
		return false
	}
	return strings.HasPrefix(mediaType, "image/") ||
		mediaType == "application/octet-stream" ||
		mediaType == "binary/octet-stream"
}
