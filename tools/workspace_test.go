package tools

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"

	"github.com/levmv/skot/agent"
	"github.com/levmv/skot/internal/canonicalpath"
	"github.com/levmv/skot/model"
)

func TestWorkspaceToolsExposeStandaloneCatalog(t *testing.T) {
	tools, root, err := NewWorkspaceTools(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(root) {
		t.Fatalf("root = %q", root)
	}
	var names []string
	for index, tool := range tools {
		names = append(names, tool.Spec.Name)
		if len(tool.Spec.InputSchema) == 0 || tool.Run == nil {
			t.Fatalf("invalid tool %#v", tool.Spec)
		}
		if (index < 4) != tool.Spec.ParallelSafe {
			t.Fatalf("tool policy = %#v", tool.Spec)
		}
	}
	if got, want := strings.Join(names, ","), "read,ls,grep,glob,edit,write"; got != want {
		t.Fatalf("tools = %q, want %q", got, want)
	}
	if _, err := agent.New(agent.Config{
		Model:   model.Info{BackendID: "test", Provider: "test", Model: "test"},
		Backend: inertModel{}, Journal: inertJournal{}, Tools: tools,
	}); err != nil {
		t.Fatalf("agent rejected tool catalog: %v", err)
	}
}

func TestSharedFilesystemConstructorsRejectUninitializedAccess(t *testing.T) {
	access := &FilesystemAccess{}
	if _, _, err := NewWorkspaceToolsWithAccess(access); err == nil || !strings.Contains(err.Error(), "uninitialized") {
		t.Fatalf("workspace tools error = %v", err)
	}
	if _, err := NewProcessManagerWithAccess(access, t.TempDir(), t.TempDir()); err == nil || !strings.Contains(err.Error(), "uninitialized") {
		t.Fatalf("process manager error = %v", err)
	}
}

func TestReadAndLSReturnBoundedStructuredText(t *testing.T) {
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "docs", "note.txt"), "one\ntwo\nthree\n")
	mustWriteFile(t, filepath.Join(root, "two words.txt"), "spaced\n")
	if err := os.Symlink("docs", filepath.Join(root, "current")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	tools, _, err := NewWorkspaceTools(root)
	if err != nil {
		t.Fatal(err)
	}
	read := mustRunTool(t, tools, "read", `{"path":"docs/note.txt","offset":2,"limit":1}`)
	if !strings.Contains(read, "     2\ttwo") || !strings.Contains(read, "offset=3") ||
		!strings.Contains(read, "truncated: true") ||
		!regexp.MustCompile(`(?m)^sha256: [0-9a-f]{64}$`).MatchString(read) {
		t.Fatalf("read result = %q", read)
	}
	list := mustRunTool(t, tools, "ls", `{}`)
	if !strings.Contains(list, "dir\tdocs/") || !strings.Contains(list, "symlink\tcurrent -> docs") ||
		!strings.Contains(list, "file\t\"two words.txt\"") {
		t.Fatalf("ls result = %q", list)
	}
}

func TestReadNegativeOffsetCountsFromEnd(t *testing.T) {
	root := t.TempDir()
	tools, _, err := NewWorkspaceTools(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		content string
		offset  int
		start   int
		limit   int
	}{
		{"one\ntwo\nthree\n", -1, 3, 10},
		{"one\ntwo\nthree", -2, 2, 1},
		{"one\r\n\r\nthree\r\n", -2, 2, 10},
		{"one\ntwo", -50, 1, 10},
		{"", -1, 1, 10},
	} {
		mustWriteFile(t, filepath.Join(root, "note.txt"), test.content)
		read := func(offset int) string {
			return mustRunTool(t, tools, "read", fmt.Sprintf(`{"path":"note.txt","offset":%d,"limit":%d}`, offset, test.limit))
		}
		// The digest, line numbers and continuation must all match the absolute read.
		if got, want := read(test.offset), read(test.start); got != want {
			t.Errorf("offset %d in %q returned %q, want %q", test.offset, test.content, got, want)
		}
	}
}

func TestWorkspaceToolsEscapeInvalidUTF8Filenames(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "invalid-\xff.txt"), []byte("needle\n"), 0o644); err != nil {
		if errors.Is(err, syscall.EILSEQ) || errors.Is(err, syscall.EINVAL) {
			t.Skipf("filesystem does not support invalid UTF-8 filenames: %v", err)
		}
		t.Fatal(err)
	}
	tools, _, err := NewWorkspaceTools(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, arguments, want string
	}{
		{name: "ls", arguments: `{}`, want: "file\t" + `"invalid-\xff.txt"`},
		{name: "grep", arguments: `{"pattern":"needle"}`, want: `"./invalid-\xff.txt":1:needle`},
		{name: "glob", arguments: `{"pattern":"*.txt"}`, want: `"./invalid-\xff.txt"`},
	} {
		t.Run(test.name, func(t *testing.T) {
			output := mustRunTool(t, tools, test.name, test.arguments)
			if !strings.Contains(output, test.want) {
				t.Fatalf("output = %q, want %q", output, test.want)
			}
		})
	}
}

func TestReadReturnsNormalizedPNGAndJPEGContent(t *testing.T) {
	for _, test := range []struct {
		name, extension, mediaType, decodedFormat string
		encode                                    func(*os.File, image.Image) error
	}{
		{name: "PNG", extension: "png", mediaType: "image/png", decodedFormat: "png", encode: func(file *os.File, source image.Image) error {
			return png.Encode(file, source)
		}},
		{name: "JPEG", extension: "data", mediaType: "image/jpeg", decodedFormat: "jpeg", encode: func(file *os.File, source image.Image) error {
			return jpeg.Encode(file, source, nil)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "screens", "wide."+test.extension)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			file, err := os.Create(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := test.encode(file, image.NewNRGBA(image.Rect(0, 0, 2400, 12))); err != nil {
				_ = file.Close()
				t.Fatal(err)
			}
			if err := file.Close(); err != nil {
				t.Fatal(err)
			}

			workspaceTools, _, err := NewWorkspaceTools(root)
			if err != nil {
				t.Fatal(err)
			}
			output, err := runTool(workspaceTools, "read", fmt.Sprintf(`{"path":"screens/wide.%s","offset":99,"limit":1}`, test.extension))
			if err != nil {
				t.Fatal(err)
			}
			if !output.Content.HasImage() || len(output.Content) != 2 || strings.TrimSpace(output.Content.Text()) == "" {
				t.Fatalf("read image content = %#v", output.Content)
			}
			imagePart := output.Content[1].Image
			if imagePart == nil || imagePart.MediaType != test.mediaType || imagePart.Width != 2000 || imagePart.Height != 10 || len(imagePart.Data) == 0 {
				t.Fatalf("normalized image = %#v", imagePart)
			}
			decoded, format, err := image.Decode(bytes.NewReader(imagePart.Data))
			if err != nil {
				t.Fatal(err)
			}
			if format != test.decodedFormat || decoded.Bounds().Dx() != 2000 || decoded.Bounds().Dy() != 10 {
				t.Fatalf("decode normalized image: format=%q bounds=%v", format, decoded.Bounds())
			}
		})
	}
}

func TestReadPreservesSuitableJPEGBytes(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "small.jpeg")
	var encoded bytes.Buffer
	if err := jpeg.Encode(&encoded, image.NewNRGBA(image.Rect(0, 0, 32, 16)), &jpeg.Options{Quality: 92}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, encoded.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	workspaceTools, _, err := NewWorkspaceTools(root)
	if err != nil {
		t.Fatal(err)
	}
	output, err := runTool(workspaceTools, "read", `{"path":"small.jpeg"}`)
	if err != nil {
		t.Fatal(err)
	}
	if len(output.Content) != 2 || output.Content[1].Image == nil || !bytes.Equal(output.Content[1].Image.Data, encoded.Bytes()) {
		t.Fatalf("suitable JPEG was needlessly re-encoded: %#v", output.Content)
	}
}

func TestReadUsesFirstGIFFrame(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "animated.gif")
	palette := color.Palette{color.Transparent, color.RGBA{R: 255, A: 255}, color.RGBA{B: 255, A: 255}}
	first := image.NewPaletted(image.Rect(0, 0, 4, 2), palette)
	second := image.NewPaletted(image.Rect(0, 0, 4, 2), palette)
	for index := range first.Pix {
		first.Pix[index] = 1
		second.Pix[index] = 2
	}
	var encoded bytes.Buffer
	if err := gif.EncodeAll(&encoded, &gif.GIF{Image: []*image.Paletted{first, second}, Delay: []int{0, 1}}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, encoded.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	workspaceTools, _, err := NewWorkspaceTools(root)
	if err != nil {
		t.Fatal(err)
	}
	output, err := runTool(workspaceTools, "read", `{"path":"animated.gif"}`)
	if err != nil {
		t.Fatal(err)
	}
	imagePart := output.Content[1].Image
	if imagePart == nil || imagePart.MediaType != "image/png" {
		t.Fatalf("GIF content = %#v", output.Content)
	}
	decoded, format, err := image.Decode(bytes.NewReader(imagePart.Data))
	if err != nil {
		t.Fatal(err)
	}
	red, _, blue, _ := decoded.At(0, 0).RGBA()
	if format != "png" || red <= blue {
		t.Fatalf("GIF first frame was not preserved: format=%q rgba=%d,_,%d,_", format, red, blue)
	}
}

func TestReadConvertsWebPToJPEG(t *testing.T) {
	const fixture = "UklGRrIBAABXRUJQVlA4TKUBAAAvSsAYAA8w//M///MfeJAkbXvaSG7m8Q3GfYSBJekwQztm/IcZlgwnmWImn2BK7aFmBtnVir6q//8VOkFE/xm4baTIu8c48ArEo6+B3zFKYln3pqClSCKX0begFTAXFOLXHSyF8cCNcZEG4OywuA4KVVfJCiArU7GAgJI8+lJP/OKMT/fBAjevg1cYB7YVkFuWga2lyPi5I0HFy5YTpWIHg0RZpkniRVW9odHAKOwosWuOGdxIyn2OvaCDvhg/we6TwadPBPbqBV58MsLmMJ8yZnOWk8SRz4N+QoyPL+MnamzMvcE1rHNEr91F9GKZPVUcS9w7PhhH36suB9qPeYb/oLk6cuTiJ0wOK3m5h1cKjW6EVZCYMK7dxcKCBdgP9HkKr9gkAO2P8GKZGWVdIAatQa+1IDpt6qyorVwdy01xdW8Jkfk6xjEXmVQQ+HQdFr6OKhIN34dXWq0+0qr6EJSCeeVLH9+gvGTLyqM65PQ44ihzlTXxQKjKbAvshXgir7Lil9w4L2bvMycmjQcqXaMCO6BlY28i+FOLzbfI1vEqxAhotocAAA=="
	data, err := base64.StdEncoding.DecodeString(fixture)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "image.webp"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	workspaceTools, _, err := NewWorkspaceTools(root)
	if err != nil {
		t.Fatal(err)
	}
	output, err := runTool(workspaceTools, "read", `{"path":"image.webp"}`)
	if err != nil {
		t.Fatal(err)
	}
	imagePart := output.Content[1].Image
	if imagePart == nil || imagePart.MediaType != "image/jpeg" {
		t.Fatalf("WebP content = %#v", output.Content)
	}
	if _, format, err := image.Decode(bytes.NewReader(imagePart.Data)); err != nil || format != "jpeg" {
		t.Fatalf("decode converted WebP: format=%q error=%v", format, err)
	}
}

func TestReadRejectsCorruptImage(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "broken.png")
	if err := os.WriteFile(path, append([]byte("\x89PNG\r\n\x1a\n"), []byte("broken")...), 0o644); err != nil {
		t.Fatal(err)
	}
	tools, _, err := NewWorkspaceTools(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runTool(tools, "read", `{"path":"broken.png"}`); err == nil {
		t.Fatalf("corrupt image error = %v", err)
	}
}

func TestReadTreatsBMTextAsUTF8AndRejectsRealBMP(t *testing.T) {
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "notes.txt"), "BM25 ranking algorithm\nsecond line\n")
	// Minimal 1x1 24-bit BMP header (14-byte file header + 40-byte BITMAPINFOHEADER + 4-byte pixel row).
	bmp := make([]byte, 58)
	bmp[0], bmp[1] = 'B', 'M'
	bmp[2] = 58
	bmp[10] = 54
	bmp[14] = 40
	bmp[18] = 1
	bmp[22] = 1
	bmp[26] = 1
	bmp[28] = 24
	if err := os.WriteFile(filepath.Join(root, "sample.bmp"), bmp, 0o644); err != nil {
		t.Fatal(err)
	}
	tools, _, err := NewWorkspaceTools(root)
	if err != nil {
		t.Fatal(err)
	}
	text := mustRunTool(t, tools, "read", `{"path":"notes.txt"}`)
	if !strings.Contains(text, "BM25 ranking algorithm") {
		t.Fatalf("BM text read = %q", text)
	}
	if _, err := runTool(tools, "read", `{"path":"sample.bmp"}`); err == nil || !strings.Contains(err.Error(), `unsupported image format "image/bmp"`) {
		t.Fatalf("real BMP error = %v", err)
	}
}

func TestSearchToolsHonorIgnoresAndNeedNoExternalBinary(t *testing.T) {
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, ".git", "secret.go"), "needle\n")
	mustWriteFile(t, filepath.Join(root, ".config", "settings.go"), "needle\n")
	mustWriteFile(t, filepath.Join(root, "ignored", "inside.go"), "needle\n")
	mustWriteFile(t, filepath.Join(root, ".gitignore"), "ignored/\n")
	mustWriteFile(t, filepath.Join(root, "pkg", "visible.go"), "needle\n")
	tools, _, err := NewWorkspaceTools(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", "")
	grep := mustRunTool(t, tools, "grep", `{"pattern":"needle","include":"*.go"}`)
	if !strings.Contains(grep, "pkg/visible.go") || !strings.Contains(grep, ".config/settings.go") ||
		strings.Contains(grep, ".git/") || strings.Contains(grep, "ignored/") {
		t.Fatalf("grep result = %q", grep)
	}
	glob := mustRunTool(t, tools, "glob", `{"pattern":"**/*.go"}`)
	if !strings.Contains(glob, "pkg/visible.go") || !strings.Contains(glob, ".config/settings.go") ||
		!strings.Contains(glob, "ignored/inside.go") || strings.Contains(glob, ".git/") {
		t.Fatalf("glob result = %q", glob)
	}
}

func TestWorkspaceToolsConfineReadsAndWrites(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	mustWriteFile(t, filepath.Join(outside, "secret.txt"), "secret\n")
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	access, err := NewFilesystemAccess(root, ScopeWorkspace, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	workspace, err := newWorkspaceWithAccess(access)
	if err != nil {
		t.Fatal(err)
	}
	relativeOutside, err := filepath.Rel(root, filepath.Join(outside, "secret.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := workspace.read(context.Background(), jsonArgs(t, map[string]any{"path": relativeOutside})); err == nil {
		t.Fatal("read accepted parent traversal outside the workspace")
	}
	if _, err := workspace.read(context.Background(), `{"path":"escape/secret.txt"}`); err == nil {
		t.Fatal("read through escaping symlink was accepted")
	}
	if _, err := workspace.write(context.Background(), `{"path":"escape/new/file.txt","content":"bad"}`); err == nil {
		t.Fatal("write through escaping symlink was accepted")
	}
	if _, err := os.Stat(filepath.Join(outside, "new")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("outside directory was created: %v", err)
	}
}

func TestMachineScopeFileToolsReachExplicitExternalPaths(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	inside := filepath.Join(root, "inside.txt")
	external := filepath.Join(outside, "external.txt")
	mustWriteFile(t, inside, "workspace only\n")
	mustWriteFile(t, external, "external needle\n")
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	access, err := NewFilesystemAccess(root, ScopeMachine, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	tools, _, err := NewWorkspaceToolsWithAccess(access)
	if err != nil {
		t.Fatal(err)
	}
	canonicalExternal := filepath.ToSlash(canonicalpath.Resolve(external))

	read := mustRunTool(t, tools, "read", jsonArgs(t, map[string]any{"path": external}))
	if !strings.Contains(read, "external needle") {
		t.Fatalf("external read = %q", read)
	}
	symlinkRead := mustRunTool(t, tools, "read", `{"path":"escape/external.txt"}`)
	if !strings.Contains(symlinkRead, "external needle") {
		t.Fatalf("external symlink read = %q", symlinkRead)
	}
	relativeExternal, err := filepath.Rel(root, external)
	if err != nil {
		t.Fatal(err)
	}
	if read := mustRunTool(t, tools, "read", jsonArgs(t, map[string]any{"path": relativeExternal})); !strings.Contains(read, "external needle") {
		t.Fatalf("relative escape read = %q", read)
	}
	list := mustRunTool(t, tools, "ls", jsonArgs(t, map[string]any{"path": outside}))
	if !strings.Contains(list, "external.txt") {
		t.Fatalf("external ls = %q", list)
	}
	grep := mustRunTool(t, tools, "grep", jsonArgs(t, map[string]any{"pattern": "needle", "path": outside}))
	if !strings.Contains(grep, canonicalExternal+":1:external needle") {
		t.Fatalf("external grep = %q", grep)
	}
	grepFile := mustRunTool(t, tools, "grep", jsonArgs(t, map[string]any{"pattern": "needle", "path": external}))
	if !strings.Contains(grepFile, canonicalExternal+":1:external needle") {
		t.Fatalf("external-file grep = %q", grepFile)
	}
	glob := mustRunTool(t, tools, "glob", jsonArgs(t, map[string]any{"pattern": "*.txt", "path": outside}))
	if !strings.Contains(glob, canonicalExternal) {
		t.Fatalf("external glob = %q", glob)
	}
	if omitted := mustRunTool(t, tools, "grep", `{"pattern":"external needle"}`); omitted != "no matches\n" {
		t.Fatalf("omitted grep left workspace = %q", omitted)
	}

	edit, err := runTool(tools, "edit", jsonArgs(t, map[string]any{
		"path": external, "old_text": "external", "new_text": "changed",
	}))
	if err != nil {
		t.Fatal(err)
	}
	change, ok := agent.FileChangeFromDetail(edit.Details[0])
	if !ok || change.Path != canonicalExternal {
		t.Fatalf("external edit detail = %#v, ok=%v", change, ok)
	}
	created := filepath.Join(outside, "nested", "created.txt")
	write, err := runTool(tools, "write", jsonArgs(t, map[string]any{"path": created, "content": "created\n"}))
	if err != nil {
		t.Fatal(err)
	}
	change, ok = agent.FileChangeFromDetail(write.Details[0])
	if !ok || change.Path != filepath.ToSlash(canonicalpath.Resolve(created)) {
		t.Fatalf("external write detail = %#v, ok=%v", change, ok)
	}
	throughAlias := filepath.Join(outside, "through-alias.txt")
	write, err = runTool(tools, "write", `{"path":"escape/through-alias.txt","content":"alias\n"}`)
	if err != nil {
		t.Fatal(err)
	}
	change, ok = agent.FileChangeFromDetail(write.Details[0])
	if !ok || change.Path != filepath.ToSlash(canonicalpath.Resolve(throughAlias)) {
		t.Fatalf("external alias write detail = %#v, ok=%v", change, ok)
	}
}

func TestMachineScopeSearchesThroughExternalAliasIntoWorkspace(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	inside := filepath.Join(root, "inside.txt")
	mustWriteFile(t, inside, "workspace backlink\n")
	alias := filepath.Join(outside, "workspace-alias")
	if err := os.Symlink(root, alias); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	access, err := NewFilesystemAccess(root, ScopeMachine, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	tools, _, err := NewWorkspaceToolsWithAccess(access)
	if err != nil {
		t.Fatal(err)
	}
	grep := mustRunTool(t, tools, "grep", jsonArgs(t, map[string]any{
		"pattern": "backlink", "path": alias,
	}))
	want := filepath.ToSlash(canonicalpath.Resolve(inside)) + ":1:workspace backlink"
	if !strings.Contains(grep, want) {
		t.Fatalf("external-alias grep = %q; want %q", grep, want)
	}
}

func TestWorkspaceScopeAcceptsAbsoluteInsideAndRejectsExternalPaths(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	inside := filepath.Join(root, "inside.txt")
	external := filepath.Join(outside, "external.txt")
	mustWriteFile(t, inside, "inside\n")
	mustWriteFile(t, external, "outside\n")
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	workspaceAlias := filepath.Join(outside, "workspace-alias")
	if err := os.Symlink(root, workspaceAlias); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	access, err := NewFilesystemAccess(root, ScopeWorkspace, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	tools, _, err := NewWorkspaceToolsWithAccess(access)
	if err != nil {
		t.Fatal(err)
	}
	if read := mustRunTool(t, tools, "read", jsonArgs(t, map[string]any{"path": inside})); !strings.Contains(read, "inside") {
		t.Fatalf("absolute in-workspace read = %q", read)
	}
	if read := mustRunTool(t, tools, "read", jsonArgs(t, map[string]any{"path": filepath.Join(workspaceAlias, "inside.txt")})); !strings.Contains(read, "inside") {
		t.Fatalf("absolute workspace-alias read = %q", read)
	}
	createdInside := filepath.Join(canonicalpath.Resolve(root), "created.txt")
	write, err := runTool(tools, "write", jsonArgs(t, map[string]any{"path": createdInside, "content": "inside\n"}))
	if err != nil {
		t.Fatal(err)
	}
	change, ok := agent.FileChangeFromDetail(write.Details[0])
	if !ok || change.Path != "created.txt" {
		t.Fatalf("absolute in-workspace write detail = %#v, ok=%v", change, ok)
	}

	for _, test := range []struct {
		name string
		args map[string]any
	}{
		{name: "read", args: map[string]any{"path": external}},
		{name: "read", args: map[string]any{"path": "escape/external.txt"}},
		{name: "ls", args: map[string]any{"path": outside}},
		{name: "grep", args: map[string]any{"pattern": "outside", "path": outside}},
		{name: "glob", args: map[string]any{"pattern": "*.txt", "path": outside}},
		{name: "edit", args: map[string]any{"path": external, "old_text": "outside", "new_text": "changed"}},
		{name: "write", args: map[string]any{"path": filepath.Join(outside, "new.txt"), "content": "bad"}},
	} {
		if _, err := runTool(tools, test.name, jsonArgs(t, test.args)); err == nil || !strings.Contains(err.Error(), "scope") {
			t.Fatalf("%s external error = %v", test.name, err)
		}
	}
}

func TestWorkspaceScopeRejectsSiblingPathWithSharedPrefix(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "workspace")
	siblingFile := filepath.Join(parent, "workspace-other", "sibling.txt")
	mustWriteFile(t, filepath.Join(root, "inside.txt"), "inside\n")
	mustWriteFile(t, siblingFile, "sibling\n")
	access, err := NewFilesystemAccess(root, ScopeWorkspace, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	tools, _, err := NewWorkspaceToolsWithAccess(access)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runTool(tools, "read", jsonArgs(t, map[string]any{"path": siblingFile})); err == nil || !strings.Contains(err.Error(), "scope") {
		t.Fatalf("sibling-prefix read error = %v", err)
	}
}

func TestSharedFilesystemAccessSwitchesFileTools(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	external := filepath.Join(outside, "external.txt")
	mustWriteFile(t, external, "external\n")
	access, err := NewFilesystemAccess(root, ScopeMachine, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	tools, _, err := NewWorkspaceToolsWithAccess(access)
	if err != nil {
		t.Fatal(err)
	}
	manager, err := NewProcessManagerWithAccess(access, t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Close() })
	if _, err := runTool(tools, "read", jsonArgs(t, map[string]any{"path": external})); err != nil {
		t.Fatalf("machine read: %v", err)
	}
	if err := setScopeAfter(manager, ScopeWorkspace, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := runTool(tools, "read", jsonArgs(t, map[string]any{"path": external})); err == nil || !strings.Contains(err.Error(), "scope") {
		t.Fatalf("file tools did not observe switched scope: %v", err)
	}
}

func TestMachineScopeStillFiltersExternalProtectedPaths(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	secretDir := filepath.Join(outside, "private")
	secret := filepath.Join(secretDir, "secret.txt")
	public := filepath.Join(outside, "public.txt")
	mustWriteFile(t, secret, "needle secret\n")
	mustWriteFile(t, public, "needle public\n")
	protection, err := NewProtectedPathPolicy(root, []string{secretDir})
	if err != nil {
		t.Fatal(err)
	}
	access, err := NewFilesystemAccess(root, ScopeMachine, nil, protection)
	if err != nil {
		t.Fatal(err)
	}
	tools, _, err := NewWorkspaceToolsWithAccess(access)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runTool(tools, "read", jsonArgs(t, map[string]any{"path": secret})); err == nil || !strings.Contains(err.Error(), "protected") {
		t.Fatalf("protected external read error = %v", err)
	}
	if _, err := runTool(tools, "write", jsonArgs(t, map[string]any{
		"path": filepath.Join(secretDir, "missing", "new.txt"), "content": "secret",
	})); err == nil || !strings.Contains(err.Error(), "protected") {
		t.Fatalf("protected external write error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(secretDir, "missing")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("protected write created parent: %v", err)
	}
	list := mustRunTool(t, tools, "ls", jsonArgs(t, map[string]any{"path": outside}))
	if !strings.Contains(list, "public.txt") || strings.Contains(list, "private") {
		t.Fatalf("external protected ls = %q", list)
	}
	canonicalPublic := filepath.ToSlash(canonicalpath.Resolve(public))
	grep := mustRunTool(t, tools, "grep", jsonArgs(t, map[string]any{"pattern": "needle", "path": outside}))
	if !strings.Contains(grep, canonicalPublic) || strings.Contains(grep, "secret.txt") {
		t.Fatalf("external protected grep = %q", grep)
	}
	glob := mustRunTool(t, tools, "glob", jsonArgs(t, map[string]any{"pattern": "**/*.txt", "path": outside}))
	if !strings.Contains(glob, canonicalPublic) || strings.Contains(glob, "secret.txt") {
		t.Fatalf("external protected glob = %q", glob)
	}
}

func TestWorkspaceToolsHideProtectedPathsAndAliases(t *testing.T) {
	root := t.TempDir()
	protectedDir := filepath.Join(root, "private")
	mustWriteFile(t, filepath.Join(protectedDir, "secret.txt"), "needle secret\n")
	mustWriteFile(t, filepath.Join(root, "public.txt"), "needle public\n")
	if err := os.Symlink("private", filepath.Join(root, "private-alias")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	policy, err := NewProtectedPathPolicy(root, []string{"private"})
	if err != nil {
		t.Fatal(err)
	}
	tools, _, err := NewWorkspaceToolsWithProtection(root, policy)
	if err != nil {
		t.Fatal(err)
	}

	for _, test := range []struct {
		name string
		args string
	}{
		{name: "read", args: `{"path":"private/secret.txt"}`},
		{name: "read", args: `{"path":"private-alias/secret.txt"}`},
		{name: "edit", args: `{"path":"private/secret.txt","old_text":"secret","new_text":"changed"}`},
		{name: "write", args: `{"path":"private/new/note.txt","content":"changed"}`},
	} {
		if _, err := runTool(tools, test.name, test.args); err == nil || !strings.Contains(err.Error(), "protected") {
			t.Fatalf("%s(%s) error = %v", test.name, test.args, err)
		}
	}
	if _, err := os.Stat(filepath.Join(protectedDir, "new")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("write created a protected parent: %v", err)
	}
	list := mustRunTool(t, tools, "ls", `{}`)
	if !strings.Contains(list, "public.txt") || strings.Contains(list, "private") {
		t.Fatalf("ls result = %q", list)
	}
	grep := mustRunTool(t, tools, "grep", `{"pattern":"needle"}`)
	if !strings.Contains(grep, "public.txt") || strings.Contains(grep, "secret.txt") {
		t.Fatalf("grep result = %q", grep)
	}
	glob := mustRunTool(t, tools, "glob", `{"pattern":"**/*.txt"}`)
	if !strings.Contains(glob, "public.txt") || strings.Contains(glob, "secret.txt") {
		t.Fatalf("glob result = %q", glob)
	}

}

func TestEditAndWriteUseHashesAndAtomicReplacement(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "note.txt")
	mustWriteFile(t, path, "alpha\nbeta\n")
	tools, _, err := NewWorkspaceTools(root)
	if err != nil {
		t.Fatal(err)
	}
	read := mustRunTool(t, tools, "read", `{"path":"note.txt"}`)
	digest := regexp.MustCompile(`(?m)^sha256: ([0-9a-f]{64})$`).FindStringSubmatch(read)
	if len(digest) != 2 {
		t.Fatalf("read digest missing: %q", read)
	}
	editOutput, err := runTool(tools, "edit", `{"path":"note.txt","old_text":"beta","new_text":"gamma"}`)
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^operation: edited\nsha256: [0-9a-f]{64}\n$`).MatchString(editOutput.Content.Text()) {
		t.Fatalf("edit result = %q", editOutput.Content.Text())
	}
	if len(editOutput.Details) != 1 {
		t.Fatalf("edit details = %#v", editOutput.Details)
	}
	editChange, ok := agent.FileChangeFromDetail(editOutput.Details[0])
	if !ok || editChange.Path != "note.txt" || editChange.Operation != "edited" || editChange.Additions != 1 || editChange.Deletions != 1 {
		t.Fatalf("edit change = %#v, ok=%v", editChange, ok)
	}
	if _, err := runTool(tools, "write", `{"path":"note.txt","content":"stale","expected_sha256":"`+digest[1]+`"}`); err == nil {
		t.Fatal("write accepted a stale hash")
	}
	writeOutput, err := runTool(tools, "write", `{"path":"new/nested.txt","content":"hello\n"}`)
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^operation: created\nsha256: [0-9a-f]{64}\n$`).MatchString(writeOutput.Content.Text()) {
		t.Fatalf("write result = %q", writeOutput.Content.Text())
	}
	if len(writeOutput.Details) != 1 {
		t.Fatalf("write details = %#v", writeOutput.Details)
	}
	writeChange, ok := agent.FileChangeFromDetail(writeOutput.Details[0])
	if !ok || writeChange.Path != "new/nested.txt" || writeChange.Operation != "created" || writeChange.Additions != 1 || writeChange.Deletions != 0 {
		t.Fatalf("write change = %#v, ok=%v", writeChange, ok)
	}
	data, err := os.ReadFile(filepath.Join(root, "new", "nested.txt"))
	if err != nil || string(data) != "hello\n" {
		t.Fatalf("written file = %q, error = %v", data, err)
	}
}

func TestEditExplainsRejectedMatchesWithoutChangingFile(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "note.txt")
	tools, _, err := NewWorkspaceTools(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, file, old string
		want            []string
		unexpected      string
	}{
		{
			name: "multiple exact blocks",
			file: "head\nfirst\nsecond\nother\nfirst\nsecond\n",
			old:  "first\nsecond",
			want: []string{"2 times", "lines 2, 5"},
		},
		{
			name: "whitespace in a unique block",
			file: "head\r\nif err != nil {\r\n\treturn err  \r\n}\r\n",
			old:  "if err != nil {\n    return err\n}",
			want: []string{"CRLF", "indentation", "1 tab", "4 spaces", "trailing whitespace", "3\t\treturn err  "},
		},
		{
			name:       "ambiguous after ignoring indentation",
			file:       "head\n\treturn err\n  return err\n",
			old:        "    return err",
			want:       []string{"lines 2, 3", "whitespace"},
			unexpected: "return err",
		},
		{
			name:       "spaces inside the line are significant",
			file:       "return a + b\n",
			old:        "return a+b",
			want:       []string{"old_text"},
			unexpected: "return a + b",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			mustWriteFile(t, path, test.file)
			_, err := runTool(tools, "edit", jsonArgs(t, map[string]string{
				"path": "note.txt", "old_text": test.old, "new_text": "changed",
			}))
			if err == nil {
				t.Fatal("edit accepted a non-unique or inexact match")
			}
			for _, want := range test.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("missing %q in %q", want, err)
				}
			}
			if test.unexpected != "" && strings.Contains(err.Error(), test.unexpected) {
				t.Errorf("unexpected source excerpt in %q", err)
			}
			if data, err := os.ReadFile(path); err != nil || string(data) != test.file {
				t.Fatalf("file after rejected edit = %q, error = %v", data, err)
			}
		})
	}
}

func TestWriteAndEditRejectNULAndEditSizeLimit(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "note.txt")
	mustWriteFile(t, path, "alpha\n")
	tools, _, err := NewWorkspaceTools(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runTool(tools, "write", `{"path":"nul.txt","content":"a\u0000b"}`); err == nil || !strings.Contains(err.Error(), "NUL") {
		t.Fatalf("write with NUL error = %v", err)
	}
	if _, err := runTool(tools, "edit", `{"path":"note.txt","old_text":"alpha","new_text":"a\u0000b"}`); err == nil || !strings.Contains(err.Error(), "NUL") {
		t.Fatalf("edit with NUL error = %v", err)
	}

	fullPath := filepath.Join(root, "full.txt")
	fullContent := append(bytes.Repeat([]byte("a"), maxEditableFileSize-1), 'b')
	if err := os.WriteFile(fullPath, fullContent, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runTool(tools, "edit", `{"path":"full.txt","old_text":"b","new_text":"bb"}`); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("oversized edit error = %v", err)
	}
	after, err := os.ReadFile(fullPath)
	if err != nil || !bytes.Equal(after, fullContent) {
		t.Fatalf("original file changed after rejected oversized edit: len=%d err=%v", len(after), err)
	}
}

func TestToolArgumentsRejectUnknownFields(t *testing.T) {
	tools, _, err := NewWorkspaceTools(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runTool(tools, "ls", `{"surprise":true}`); err == nil || !strings.Contains(err.Error(), `unknown object member name "surprise"`) {
		t.Fatalf("error = %v", err)
	}
}

func runTool(tools []agent.Tool, name, arguments string) (agent.ToolOutput, error) {
	for _, tool := range tools {
		if tool.Spec.Name == name {
			return tool.Run(context.Background(), arguments)
		}
	}
	return agent.ToolOutput{}, errors.New("tool not found")
}

func mustRunTool(t *testing.T, tools []agent.Tool, name, arguments string) string {
	t.Helper()
	result, err := runTool(tools, name, arguments)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return result.Content.Text()
}

func mustWriteFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func jsonArgs(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

type inertModel struct{}

func (inertModel) Complete(context.Context, model.Request, func(model.StreamEvent)) (model.Response, error) {
	return model.Response{}, errors.New("unused")
}

type inertJournal struct{}

func (inertJournal) Append(context.Context, agent.PendingRecord) (agent.Record, error) {
	return agent.Record{}, errors.New("unused")
}

func (inertJournal) Records(context.Context) ([]agent.Record, error) { return nil, nil }

func (inertModel) ProjectModelItems(items []model.Item) []model.Item { return items }
