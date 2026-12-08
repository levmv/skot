package images_test

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/levmv/skot/images"
)

// An edit sends the previous result unchanged as a reference, keeping its
// format and resolution.
func ExampleClient_Generate() {
	client, err := images.New(images.Config{
		API: images.OpenAIImages, Provider: "openai", Model: "gpt-image-2",
		APIKey: os.Getenv("OPENAI_API_KEY"),
	})
	if err != nil {
		panic(err)
	}
	ctx := context.Background()
	created, err := client.Generate(ctx, images.Request{Prompt: "A bright living room"}, nil)
	recordAttempt(created, err) // Usage is reported even when Generate fails.
	if err != nil {
		panic(err)
	}
	edited, err := client.Generate(ctx, images.Request{
		Prompt:     "Make it darker and keep the furniture layout",
		References: []images.Image{created.Images[0]},
	}, nil)
	recordAttempt(edited, err)
	if err != nil {
		panic(err)
	}
}

func recordAttempt(images.Response, error) {}

// Use GenerateArtifacts on routes that may return file URIs. Downloading a
// public file is a separate operation and does not repeat the paid generation.
func ExampleClient_GenerateArtifacts() {
	client, err := images.New(images.Config{
		API: images.GeminiImages, Provider: "google", Model: "gemini-3-pro-image",
		APIKey: os.Getenv("GEMINI_API_KEY"),
		// For a compatible bearer-token gateway, set BaseURL (including version)
		// and use Authorizer: transport.BearerToken(key) instead of APIKey.
	})
	if err != nil {
		panic(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	result, err := client.GenerateArtifacts(ctx, images.Request{
		Prompt: "A watercolor landscape", AspectRatio: "16:9", Resolution: "2K",
	}, nil)
	fmt.Println("Generation usage:", result.Usage.Status) // Available even on error.
	if err != nil {
		panic(err)
	}
	for _, artifact := range result.Artifacts {
		img := artifact.Image
		if img == nil {
			downloaded, err := images.FetchPublicImage(ctx, *artifact.Remote, 32<<20)
			if err != nil {
				panic(err)
			}
			img = &downloaded
		}
		fmt.Printf("%s: %d bytes\n", img.MediaType, len(img.Data))
	}
}
