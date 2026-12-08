package images

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/levmv/skot/internal/publichttp"
	"github.com/levmv/skot/model"
)

func TestFetchPublicImageFollowsPublicRedirectWithoutCredentials(t *testing.T) {
	var data bytes.Buffer
	if err := png.Encode(&data, image.NewGray(image.Rect(0, 0, 7, 3))); err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "" || r.Header.Get("x-goog-api-key") != "" || r.Header.Get("Cookie") != "" || r.Header.Get("Referer") != "" {
			t.Errorf("unexpected download request headers or method")
		}
		switch r.Host {
		case "storage.test":
			if r.URL.Query().Get("sig") != "first" {
				t.Error("lost signed query")
			}
			http.SetCookie(w, &http.Cookie{Name: "session", Value: "private"})
			http.Redirect(w, r, "https://cdn.test/final?sig=second", http.StatusFound)
		case "cdn.test":
			if r.URL.Query().Get("sig") != "second" {
				t.Error("lost redirect query")
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Write(data.Bytes())
		default:
			t.Error("unexpected download host")
		}
	}))
	client := publichttp.HTTPSOnly.NewClient()
	client.Transport = server.Client().Transport // In-process HTTP, keep the production redirect policy.
	img, err := fetchPublicImage(t.Context(), RemoteImage{URI: "https://storage.test/file?sig=first", MediaType: "image/jpeg"}, int64(data.Len()), client)
	if err != nil || requests.Load() != 2 || img.MediaType != "image/png" || img.Width != 7 || img.Height != 3 || !bytes.Equal(img.Data, data.Bytes()) {
		t.Fatalf("image = %+v, requests = %d, error = %v", img, requests.Load(), err)
	}
}

func TestFetchPublicImageRejectsInvalidDestinations(t *testing.T) {
	if _, err := FetchPublicImage(t.Context(), RemoteImage{URI: "https://cdn.test/image"}, -1); !errors.Is(err, model.ErrInvalidRequest) {
		t.Errorf("negative maxBytes error = %v", err)
	}
	for _, target := range []string{"http://cdn.test/image", "https://user:secret@cdn.test/image", "https://127.0.0.1/image", "https://[fe80::1%25eth0]/image", "gs://bucket/key"} {
		if _, err := FetchPublicImage(t.Context(), RemoteImage{URI: target}, 16); !errors.Is(err, ErrURLNotAllowed) {
			t.Errorf("destination should be rejected before the request, error = %v", err)
		}
	}
	for _, target := range []string{"http://cdn.test/file", "https://127.0.0.1/file"} {
		var requests atomic.Int32
		server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			http.Redirect(w, r, target+"?sig=secret", http.StatusFound)
		}))
		client := publichttp.HTTPSOnly.NewClient()
		client.Transport = server.Client().Transport
		_, err := fetchPublicImage(t.Context(), RemoteImage{URI: "https://storage.test/file?sig=secret"}, 16, client)
		var urlErr *url.Error
		if !errors.Is(err, ErrURLNotAllowed) || errors.As(err, &urlErr) || strings.Contains(err.Error(), "secret") || !strings.Contains(err.Error(), ErrURLNotAllowed.Error()) || requests.Load() != 1 {
			t.Errorf("unsafe redirect: requests = %d, err = %v", requests.Load(), err)
		}
	}
}

func TestFetchPublicImageBoundsReadingAndHonorsCancellation(t *testing.T) {
	srv := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/large":
			w.Header().Set("Content-Encoding", "gzip")
			w.Header().Set("Content-Type", "image/png")
			z := gzip.NewWriter(w)
			io.WriteString(z, strings.Repeat("a", 8192))
			z.Close()
		case "/error-page":
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, "<html>expired</html>")
		case "/octet-error":
			w.Header().Set("Content-Type", "application/octet-stream")
			io.WriteString(w, "<Error><Code>AccessDenied</Code></Error>")
		case "/octet-avif":
			w.Header().Set("Content-Type", "application/octet-stream")
			io.WriteString(w, "avif-payload")
		case "/wait":
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		}
	}))
	remote := RemoteImage{URI: "https://cdn.test/large", MediaType: "image/png"}
	if img, err := fetchPublicImage(t.Context(), remote, 512, srv.Client()); !errors.Is(err, ErrOutputTooLarge) || len(img.Data) != 0 {
		t.Fatalf("oversized result: %+v, %v", img, err)
	}
	remote.URI = "https://cdn.test/error-page"
	if img, err := fetchPublicImage(t.Context(), remote, 512, srv.Client()); err == nil || len(img.Data) != 0 {
		t.Fatalf("accepted error page as image: %+v", img)
	}
	remote.URI = "https://cdn.test/octet-error"
	if img, err := fetchPublicImage(t.Context(), remote, 512, srv.Client()); err == nil || len(img.Data) != 0 {
		t.Fatalf("accepted untyped error body as PNG: %+v", img)
	}
	avif, err := fetchPublicImage(t.Context(), RemoteImage{URI: "https://cdn.test/octet-avif", MediaType: "image/avif"}, 512, srv.Client())
	if err != nil || avif.MediaType != "image/avif" || string(avif.Data) != "avif-payload" {
		t.Fatalf("untyped non-sniffed image = %+v, err = %v", avif, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	remote.URI = "https://cdn.test/wait"
	if _, err := fetchPublicImage(ctx, remote, 512, srv.Client()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("canceled download error = %v", err)
	}
}
