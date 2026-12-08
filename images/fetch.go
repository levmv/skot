package images

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/levmv/skot/internal/publichttp"
	"github.com/levmv/skot/model"
)

// ErrURLNotAllowed identifies a remote image URL rejected by FetchPublicImage's
// public HTTPS destination policy.
var ErrURLNotAllowed = publichttp.ErrURLNotAllowed

var publicImageClient = publichttp.HTTPSOnly.NewClient()

// FetchPublicImage downloads one RemoteImage from a public HTTPS URL. It does
// not use the generation route's client, credentials, cookies, headers, or
// proxy. Redirects are allowed only to other public HTTPS destinations; rejected
// URLs carry ErrURLNotAllowed. For private resources use the storage service's
// own client instead.
//
// maxBytes limits decompressed file bytes; zero selects 256 MiB. Responses
// above maxBytes carry ErrOutputTooLarge. The context bounds the whole
// download; without a deadline it times out after one minute. A download error
// says nothing about the outcome or cost of generation.
func FetchPublicImage(ctx context.Context, remote RemoteImage, maxBytes int64) (Image, error) {
	return fetchPublicImage(ctx, remote, maxBytes, publicImageClient)
}

func fetchPublicImage(ctx context.Context, remote RemoteImage, maxBytes int64, client *http.Client) (Image, error) {
	if maxBytes < 0 {
		return Image{}, model.MarkInvalidRequest(errors.New("maximum download bytes cannot be negative"))
	}
	if maxBytes == 0 {
		maxBytes = defaultMaxResponseBytes
	}
	target, err := publichttp.HTTPSOnly.ParseURL(remote.URI)
	if err != nil {
		return Image{}, err
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Minute)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return Image{}, errors.New("invalid image download URL")
	}
	req.Header.Set("Accept", "image/*, application/octet-stream;q=0.8")
	req.Header.Set("User-Agent", "Skot")
	resp, err := client.Do(req)
	if err != nil {
		return Image{}, sanitizeDownloadError(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return Image{}, fmt.Errorf("image download returned HTTP %d", resp.StatusCode)
	}
	if resp.ContentLength > maxBytes {
		return Image{}, fmt.Errorf("%w: image download exceeds %d bytes", ErrOutputTooLarge, maxBytes)
	}
	data, err := io.ReadAll(&limitedBody{body: resp.Body, remaining: maxBytes, limit: maxBytes})
	if errors.Is(err, ErrOutputTooLarge) {
		return Image{}, fmt.Errorf("read image download: %w", err)
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return Image{}, ctxErr
	}
	if err != nil {
		return Image{}, fmt.Errorf("read image download: %w", err)
	}
	if len(data) == 0 {
		return Image{}, errors.New("empty image download")
	}
	// Reject explicit non-image types. For untyped binary downloads, prefer
	// recognized file headers and fall back to remote.MediaType only for formats
	// that imageFromBytes does not sniff (such as AVIF or SVG), so an error body
	// served as octet-stream is not accepted as PNG/JPEG/GIF/WebP.
	respType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	untyped := respType == "" || respType == "application/octet-stream" || respType == "binary/octet-stream"
	if !untyped && !strings.HasPrefix(respType, "image/") {
		return Image{}, fmt.Errorf("download returned non-image content type %q", respType)
	}
	image := imageFromBytes(data, respType)
	if image.MediaType == "" && untyped {
		if remoteType := imageMediaType(remote.MediaType); !isSniffedImageType(remoteType) {
			image.MediaType = remoteType
		}
	}
	if image.MediaType == "" {
		return Image{}, errors.New("download is not a recognized or reported image")
	}
	return image, nil
}

func isSniffedImageType(mediaType string) bool {
	switch mediaType {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
		return true
	default:
		return false
	}
}

// sanitizeDownloadError removes net/http *url.Error wrappers, which embed the
// request or redirect target URL and can disclose short-lived signatures, while
// keeping the underlying cause for diagnostics and errors.Is/As.
func sanitizeDownloadError(err error) error {
	for {
		var urlErr *url.Error
		if !errors.As(err, &urlErr) {
			return fmt.Errorf("image download failed: %w", err)
		}
		if urlErr.Err == nil {
			return errors.New("image download failed")
		}
		err = urlErr.Err
	}
}
