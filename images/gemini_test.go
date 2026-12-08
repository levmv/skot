package images_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/levmv/skot/images"
	"github.com/levmv/skot/model"
	"github.com/levmv/skot/model/transport"
)

func TestGeminiGenerateAndEdit(t *testing.T) {
	png := testPNG(t, 3, 2)
	encoded := base64.StdEncoding.EncodeToString(png)
	for _, edit := range []bool{false, true} {
		t.Run(map[bool]string{false: "Google", true: "compatible gateway"}[edit], func(t *testing.T) {
			host, path := "generativelanguage.googleapis.com", "/v1beta/models/a%2Fb%3Fc:generateContent"
			cfg := images.Config{API: images.GeminiImages, Provider: "test", Model: "a/b?c", APIKey: "key"}
			req := images.Request{Prompt: " Draw "}
			want := `{"contents":[{"role":"user","parts":[{"text":" Draw "}]}],"generationConfig":{"responseModalities":["TEXT","IMAGE"]}}`
			if edit {
				host, path = "gateway.test", "/proxy/beta/models/a%2Fb%3Fc:generateContent"
				cfg.BaseURL, cfg.APIKey, cfg.Authorizer = "https://gateway.test/proxy/beta/", "", transport.BearerToken("key")
				req.References = []images.Image{{Data: png, MediaType: "image/png"}, {Data: []byte("second"), MediaType: "Image/JPEG"}}
				req.Count, req.AspectRatio, req.Resolution = 1, "4:3", "2K"
				want = fmt.Sprintf(`{"contents":[{"role":"user","parts":[{"text":" Draw "},{"inlineData":{"mimeType":"image/png","data":%q}},{"inlineData":{"mimeType":"image/jpeg","data":"c2Vjb25k"}}]}],"generationConfig":{"responseModalities":["TEXT","IMAGE"],"imageConfig":{"aspectRatio":"4:3","imageSize":"2K"}}}`, encoded)
			}
			var posts atomic.Int32
			srv := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				posts.Add(1)
				if r.Method != "POST" || r.Host != host || r.URL.RequestURI() != path || r.Header.Get("Accept") != "application/json" {
					t.Errorf("request: %s %s%s, Accept %s", r.Method, r.Host, r.URL.RequestURI(), r.Header.Get("Accept"))
				}
				if g, b := r.Header.Get("x-goog-api-key"), r.Header.Get("Authorization"); (!edit && (g != "key" || b != "")) || (edit && (g != "" || b != "Bearer key")) {
					t.Error("wrong authorization scheme")
				}
				var gotBody, wantBody any
				if err := json.UnmarshalRead(r.Body, &gotBody); err != nil || json.Unmarshal([]byte(want), &wantBody) != nil || !reflect.DeepEqual(gotBody, wantBody) {
					t.Errorf("request body: %v, error = %v; want %s", gotBody, err, want)
				}
				w.Header().Set("X-Request-ID", "req1")
				fmt.Fprintf(w, `{"responseId":"res1","modelVersion":"actual","candidates":[{"content":{"parts":[{"thought":true,"inlineData":{"mimeType":"image/png","data":"AA=="}},{"text":"ready"},{"inlineData":{"mimeType":"image/jpeg","data":%q},"thoughtSignature":"opaque"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":12,"thoughtsTokenCount":2,"promptTokensDetails":[{"modality":"TEXT","tokenCount":2},{"modality":"IMAGE","tokenCount":3}],"candidatesTokensDetails":[{"modality":"IMAGE","tokenCount":10},{"modality":"TEXT","tokenCount":2}],"extra":7}}`, encoded)
			}))
			cfg.HTTPClient = srv.Client()
			client, err := images.New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			res, err := client.Generate(t.Context(), req, nil)
			if err != nil || posts.Load() != 1 || len(res.Images) != 1 {
				t.Fatalf("images = %d, posts = %d, error = %v", len(res.Images), posts.Load(), err)
			}
			if img := res.Images[0]; !bytes.Equal(img.Data, png) || img.MediaType != "image/png" || img.Width != 3 || img.Height != 2 {
				t.Fatalf("wrong final image: %+v", img)
			}
			wantTokens := model.TokenCounts{
				InputTokens: 5, InputTextTokens: 2, InputImageTokens: 3,
				OutputTokens: 14, ReasoningTokens: 2, OutputTextTokens: 2, OutputImageTokens: 10,
				TotalTokens: 19,
			}
			if u := res.Usage; u.RequestID != "req1" || u.ResponseID != "res1" || u.Model != "actual" || u.Status != model.UsageFinal || u.Tokens.Known() != wantTokens || len(u.Costs) != 0 || !bytes.Contains(res.RawUsage, []byte(`"extra":7`)) {
				t.Fatalf("usage = %+v, raw = %s", u, res.RawUsage)
			}
		})
	}
}

func TestGenerateArtifactsReturnsOrderedReferencesWithoutFetching(t *testing.T) {
	const uri = "https://cdn.example.test/output?signature=secret"
	for _, test := range []struct {
		api  images.API
		body string
	}{
		{images.GeminiImages, `{"candidates":[{"finishReason":"FINISH_REASON_UNSPECIFIED","content":{"parts":[{"inlineData":{"data":"AQ==","mimeType":"image/png"}},{"fileData":{"fileUri":"` + uri + `","mimeType":"image/webp"}}]}},{"content":{"parts":[{"inlineData":{"data":"Ag==","mimeType":"image/png"}}]}}]}`},
		{images.OpenAIImages, `{"data":[{"b64_json":"AQ=="},{"url":"` + uri + `","media_type":"image/webp"},{"b64_json":"Ag=="}]}`},
	} {
		t.Run(string(test.api), func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method != "POST" {
					t.Error("unexpected non-generation request")
				}
				io.WriteString(w, test.body)
			}))
			client := newClient(t, srv, images.Config{API: test.api})
			req := images.Request{Prompt: "image"}
			res, err := client.GenerateArtifacts(t.Context(), req, nil)
			a := res.Artifacts
			if err != nil || calls.Load() != 1 || len(a) != 3 || a[0].Image == nil || a[1].Remote == nil || a[2].Image == nil || a[0].Remote != nil || a[1].Image != nil || a[2].Remote != nil || !bytes.Equal(a[0].Image.Data, []byte{1}) || !bytes.Equal(a[2].Image.Data, []byte{2}) || *a[1].Remote != (images.RemoteImage{URI: uri, MediaType: "image/webp"}) {
				t.Fatalf("artifacts = %+v, calls = %d, err = %v", a, calls.Load(), err)
			}
			if res.Usage.Status != model.UsageUnavailable || res.RawUsage != nil {
				t.Fatalf("unexpected usage: %+v", res.Usage)
			}
			inline, err := client.Generate(t.Context(), req, nil)
			if !errors.Is(err, model.ErrProviderFailure) || errors.Is(err, model.ErrRequestNotSent) || strings.Contains(err.Error(), "signature") || calls.Load() != 2 || len(inline.Images) != 2 || !bytes.Equal(inline.Images[0].Data, []byte{1}) || !bytes.Equal(inline.Images[1].Data, []byte{2}) {
				t.Fatalf("inline = %+v, calls = %d, err = %v", inline, calls.Load(), err)
			}
		})
	}
}

func TestGeminiImageFailuresKeepUsageAndGoodParts(t *testing.T) {
	const part = `{"inlineData":{"mimeType":"image/png","data":"AQ=="}}`
	for _, test := range []struct {
		name, fields, code string
		kind               model.ProviderErrorKind
		images             int
		noImage            bool
	}{
		{name: "damaged part", fields: `"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"image/png","data":"%%%"}},` + part + `]}}]`, images: 1},
		{name: "text only", fields: `"candidates":[{"content":{"parts":[{"text":"nothing to draw"}]},"finishReason":"STOP"}]`, noImage: true},
		{name: "no image finish", fields: `"candidates":[{"finishReason":"NO_IMAGE"}]`, code: "no_image", noImage: true},
		{name: "image other finish", fields: `"candidates":[{"finishReason":"IMAGE_OTHER"}]`, code: "image_other"},
		{name: "blocked prompt", fields: `"promptFeedback":{"blockReason":"SAFETY"}`, code: "safety", kind: model.ProviderErrorRequest},
		{name: "blocked candidate", fields: `"candidates":[{"finishReason":"IMAGE_SAFETY","content":{"parts":[` + part + `]}}]`, code: "image_safety", kind: model.ProviderErrorRequest},
		{name: "in-band error", fields: `"error":{"code":429,"status":"RESOURCE_EXHAUSTED","message":"busy","details":[{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"3s"}]}`, code: "429", kind: model.ProviderErrorRateLimit},
	} {
		t.Run(test.name, func(t *testing.T) {
			srv := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Retry-After", "2")
				fmt.Fprintf(w, `{%s,"usageMetadata":{"promptTokenCount":4},"responseId":"res1"}`, test.fields)
			}))
			client := newClient(t, srv, images.Config{API: images.GeminiImages})
			r, err := client.Generate(t.Context(), images.Request{Prompt: "draw"}, nil)
			if !errors.Is(err, model.ErrProviderFailure) || errors.Is(err, model.ErrRequestNotSent) || errors.Is(err, images.ErrNoImage) != test.noImage || len(r.Images) != test.images || r.Usage.ResponseID != "res1" || r.Usage.Status != model.UsageFinal || r.Usage.Tokens.Known().TotalTokens != 4 || len(r.RawUsage) == 0 {
				t.Fatalf("response = %+v, error = %v", r, err)
			}
			var pe *model.ProviderError
			if test.code != "" && (!errors.As(err, &pe) || !errors.Is(pe, model.ErrProviderFailure) || pe.Code != test.code || pe.Kind != test.kind) {
				t.Fatalf("provider error = %+v, want code %s, kind %s", pe, test.code, test.kind)
			}
			if test.code == "429" && (pe.StatusCode != 0 || !pe.Retryable || pe.Type != "resource_exhausted" || pe.RetryAfter != 3*time.Second) {
				t.Fatalf("rate limit = %+v", pe)
			}
		})
	}
}

func TestRejectsUnsupportedImageOptionsBeforeSending(t *testing.T) {
	srv := httptest.NewTestServer(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("invalid request sent") }))
	for _, test := range []struct {
		api     images.API
		req     images.Request
		preview func(images.Image)
	}{
		{images.GeminiImages, images.Request{Count: 2}, nil},
		{images.GeminiImages, images.Request{}, func(images.Image) {}},
		{images.GeminiImages, images.Request{Size: "1024x1024"}, nil},
		{images.GeminiImages, images.Request{Quality: "high"}, nil},
		{images.GeminiImages, images.Request{Background: "opaque"}, nil},
		{images.GeminiImages, images.Request{Format: "png"}, nil},
		{images.GeminiImages, images.Request{Compression: new(0)}, nil},
		{images.OpenAIImages, images.Request{AspectRatio: "1:1"}, nil},
		{images.OpenRouterImages, images.Request{AspectRatio: "1:1", OpenRouter: &images.OpenRouterOptions{AspectRatio: "4:3"}}, nil},
		{images.OpenRouterImages, images.Request{Resolution: "2K", OpenRouter: &images.OpenRouterOptions{Resolution: "4K"}}, nil},
	} {
		client := newClient(t, srv, images.Config{API: test.api})
		test.req.Prompt = "draw"
		res, err := client.GenerateArtifacts(t.Context(), test.req, test.preview)
		if !errors.Is(err, model.ErrInvalidRequest) || !errors.Is(err, model.ErrRequestNotSent) || res.Usage.Status != model.UsageUnavailable {
			t.Errorf("%s %+v: %v, usage %+v", test.api, test.req, err, res.Usage)
		}
	}
}

func TestGeminiAcceptsUntypedFileDataAndRejectsSSE(t *testing.T) {
	const uri = "https://cdn.example.test/image"
	var contentType string
	var body string
	srv := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", contentType)
		io.WriteString(w, body)
	}))
	client := newClient(t, srv, images.Config{API: images.GeminiImages})

	contentType = "application/json"
	body = `{"candidates":[{"content":{"parts":[{"fileData":{"fileUri":"` + uri + `","mimeType":"application/octet-stream"}}]},"finishReason":"STOP"}]}`
	res, err := client.GenerateArtifacts(t.Context(), images.Request{Prompt: "draw"}, nil)
	if err != nil || len(res.Artifacts) != 1 || res.Artifacts[0].Remote == nil || *res.Artifacts[0].Remote != (images.RemoteImage{URI: uri}) {
		t.Fatalf("untyped fileData = %+v, err = %v", res.Artifacts, err)
	}

	contentType = "application/json"
	body = "null"
	if _, err := client.GenerateArtifacts(t.Context(), images.Request{Prompt: "draw"}, nil); !errors.Is(err, model.ErrProviderFailure) || errors.Is(err, images.ErrNoImage) {
		t.Fatalf("null body error = %v", err)
	}

	contentType = "text/event-stream"
	body = "data: {}\n\n"
	if _, err := client.GenerateArtifacts(t.Context(), images.Request{Prompt: "draw"}, nil); !errors.Is(err, model.ErrProviderFailure) || errors.Is(err, model.ErrRequestNotSent) {
		t.Fatalf("unexpected SSE error = %v", err)
	}
}
