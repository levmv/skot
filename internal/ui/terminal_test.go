package ui

import (
	"strings"
	"testing"
)

func TestSanitizeTerminalTextRemovesCSIAndStringControls(t *testing.T) {
	input := "safe\x1b[31mred\x1b[0m " +
		"\x1b]52;c;Y2xpcGJvYXJk\aafter " +
		"\x1bP1;2|device-control\x1b\\done\b\r"
	want := "safered after done"
	if got := sanitizeTerminalText(input); got != want {
		t.Fatalf("sanitizeTerminalText() = %q, want %q", got, want)
	}
}

func TestAnswerTextRendersMarkdownOnlyForStyledOutput(t *testing.T) {
	answer := "## Result\nUse **this**:\n```sh\ngo test ./...\n```"
	t.Setenv("NO_COLOR", "")
	t.Setenv("SK_COLOR", "")
	if got := AnswerText(&strings.Builder{}, answer); got != answer {
		t.Fatalf("unstyled answer = %q, want original Markdown", got)
	}

	t.Setenv("SK_COLOR", "always")
	got := AnswerText(&strings.Builder{}, answer)
	if strings.Contains(got, "## ") || strings.Contains(got, "**") || strings.Contains(got, "```") {
		t.Fatalf("styled answer kept Markdown markers: %q", got)
	}
	for _, want := range []string{"Result", "this", "go test ./..."} {
		if !strings.Contains(got, want) {
			t.Fatalf("styled answer missed %q: %q", want, got)
		}
	}
}

func TestTerminalCapabilitiesRespectTermCIAndColorEnv(t *testing.T) {
	tests := []struct {
		name         string
		isTerminal   bool
		term         string
		ci           string
		noColor      string
		skColor      string
		wantStyle    bool
		wantProgress bool
		wantScreen   bool
	}{
		{
			name: "capable terminal", isTerminal: true, term: "xterm-256color",
			wantStyle: true, wantProgress: true, wantScreen: true,
		},
		{
			name: "dumb terminal", isTerminal: true, term: "dumb",
			wantStyle: false, wantProgress: false, wantScreen: false,
		},
		{
			name: "dumb terminal uppercase", isTerminal: true, term: "DUMB",
			wantStyle: false, wantProgress: false, wantScreen: false,
		},
		{
			name: "unset term", isTerminal: true, term: "",
			wantStyle: false, wantProgress: false, wantScreen: false,
		},
		{
			name: "dumb terminal with SK_COLOR=always styles static output only", isTerminal: true, term: "dumb", skColor: "always",
			wantStyle: true, wantProgress: false, wantScreen: false,
		},
		{
			name: "NO_COLOR disables styling and progress", isTerminal: true, term: "xterm-256color", noColor: "1",
			wantStyle: false, wantProgress: false, wantScreen: true,
		},
		{
			name: "SK_COLOR=never disables styling and progress", isTerminal: true, term: "xterm-256color", skColor: "never",
			wantStyle: false, wantProgress: false, wantScreen: true,
		},
		{
			name: "CI=true disables live progress", isTerminal: true, term: "xterm-256color", ci: "true",
			wantStyle: true, wantProgress: false, wantScreen: true,
		},
		{
			name: "CI=1 with SK_COLOR=always still disables live progress", isTerminal: true, term: "xterm-256color", ci: "1", skColor: "always",
			wantStyle: true, wantProgress: false, wantScreen: true,
		},
		{
			name: "CI=false allows live progress", isTerminal: true, term: "xterm-256color", ci: "false",
			wantStyle: true, wantProgress: true, wantScreen: true,
		},
		{
			name: "CI=0 allows live progress", isTerminal: true, term: "xterm-256color", ci: "0",
			wantStyle: true, wantProgress: true, wantScreen: true,
		},
		{
			name: "non-terminal with SK_COLOR=always", isTerminal: false, term: "xterm-256color", skColor: "always",
			wantStyle: true, wantProgress: false, wantScreen: false,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("TERM", test.term)
			t.Setenv("CI", test.ci)
			t.Setenv("NO_COLOR", test.noColor)
			t.Setenv("SK_COLOR", test.skColor)

			if got := shouldUseTerminalStyle(test.isTerminal); got != test.wantStyle {
				t.Errorf("shouldUseTerminalStyle(%t) = %t, want %t", test.isTerminal, got, test.wantStyle)
			}
			if got := canUseAnswerProgress(test.isTerminal); got != test.wantProgress {
				t.Errorf("canUseAnswerProgress(%t) = %t, want %t", test.isTerminal, got, test.wantProgress)
			}
			if got := canUseTerminalScreen(test.isTerminal, test.isTerminal); got != test.wantScreen {
				t.Errorf("canUseTerminalScreen(%t, %t) = %t, want %t", test.isTerminal, test.isTerminal, got, test.wantScreen)
			}
		})
	}
}

func TestAssistantStreamSanitizesAcrossChunks(t *testing.T) {
	type chunk struct{ text, want string }
	for _, test := range []struct {
		name   string
		chunks []chunk
	}{
		{"CSI", []chunk{
			{"До \x1b", "До "},
			{"[3", "До "},
			{"1mкрасный\x1b[0", "До красный"},
			{"m\n\t世界 🙂", "До красный\n\t世界 🙂"},
		}},
		{"OSC with BEL", []chunk{
			{"before\x1b]0;hidden", "before"},
			{" title", "before"},
			{"\aafter", "beforeafter"},
		}},
		{"OSC with ST", []chunk{
			{"before\x1b]52;c;hidden", "before"},
			{" clipboard\x1b", "before"},
			{"\\after", "beforeafter"},
		}},
		{"DCS", []chunk{
			{"before\x1bP1;2|hidden\a", "before"},
			{" payload\x1b", "before"},
			{"\\after", "beforeafter"},
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			var transcript transcriptState
			transcript.startAttempt("response")
			for index, chunk := range test.chunks {
				transcript.appendAssistant("response", chunk.text)
				var got strings.Builder
				for _, block := range transcript.blocks {
					got.WriteString(block.text)
				}
				if got.String() != chunk.want {
					t.Fatalf("after chunk %d: streamed text = %q, want %q", index+1, got.String(), chunk.want)
				}
			}
		})
	}
}

func TestAssistantControlDoesNotCarryIntoNextAttempt(t *testing.T) {
	var transcript transcriptState
	transcript.startAttempt("first")
	transcript.appendAssistant("first", "\x1b]0;unfinished title")
	transcript.startAttempt("next")
	transcript.appendAssistant("next", "visible response")
	if len(transcript.blocks) != 1 || transcript.blocks[0].text != "visible response" {
		t.Fatalf("next attempt transcript = %+v", transcript.blocks)
	}
}
