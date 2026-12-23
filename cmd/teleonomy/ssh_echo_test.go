package main

import (
	"bytes"
	"testing"
)

func TestSSHEchoReconcilesRemoteOutput(t *testing.T) {
	var out bytes.Buffer
	echo := sshEcho{out: &out, width: 80}

	remote := func(input, want string) {
		t.Helper()
		out.Reset()
		if err := echo.remote([]byte(input)); err != nil {
			t.Fatal(err)
		}
		if got := out.String(); got != want {
			t.Fatalf("remote output = %q, want %q", got, want)
		}
	}
	input := func(typed, want string) {
		t.Helper()
		out.Reset()
		if err := echo.input([]byte(typed)); err != nil {
			t.Fatal(err)
		}
		if got := out.String(); got != want {
			t.Fatalf("prediction = %q, want %q", got, want)
		}
	}
	remote("\r\x1b[32mproject$\x1b[0m ", "\r\x1b[32mproject$\x1b[0m ")
	input("abc", "abc")
	remote("a", "\x1b[3D\x1b[3Xabc")
	remote("bc", "\x1b[2D\x1b[2Xbc")
	input("\r", "\r\n")
	remote("\r\nproject$ ", "\x1b[A\x1b[12C\r\nproject$ ")
	input("x", "x")
	remote("y", "\x1b[1D\x1b[1Xy")
	input("z", "") // The remote does not echo what is typed here.
	input("\r", "")
	remote("\x1b[?1049h\x1b[Hproject$ ", "\x1b[?1049h\x1b[Hproject$ ")
	input("a", "a")
}

// atPrompt returns a preview whose remote has echoed text typed at a prompt.
func atPrompt(t *testing.T, out *bytes.Buffer, text string) *sshEcho {
	t.Helper()
	echo := &sshEcho{out: out, width: 80, height: 24}
	if err := echo.remote([]byte("\r$ ")); err != nil {
		t.Fatal(err)
	}
	for i := range text {
		if err := echo.input([]byte{text[i]}); err != nil {
			t.Fatal(err)
		}
	}
	if err := echo.remote([]byte(text)); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	return echo
}

func TestSSHEchoPassesThroughUnsupportedInputAndModes(t *testing.T) {
	for _, tc := range []struct {
		name   string
		remote []string
		typed  string
	}{
		{"password", []string{"\rPassword: "}, "abc"},
		{"decorated password", []string{"\r\x1b[1mEnter PASSWORD > \x1b[0m"}, "abc"},
		{"alternate screen", []string{"\x1b[?1049h\x1b[1;1Happ> "}, "abc"},
		{"split control sequence", []string{"\rproject$ ", "\x1b["}, "abc"},
		{"paste sequence", []string{"\rproject$ "}, "\x1b[200~ls\x1b[201~"},
		{"non-ASCII", []string{"\rproject$ "}, "日"},
		{"PIN after a prompt marker", []string{"\r# Enter PIN: "}, "1234"},
		{"heading in vim", []string{"\x1b[?1049h\x1b[1;1H# Title\x1b[1;3H"}, "xj"},
		{"left tmux pane", []string{"\x1b[?1049h\x1b[1;10H│\x1b[1;1H$ "}, "abc"},
		{"right margin", []string{"\r01234567890123$ "}, "xyz"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			echo := sshEcho{out: &out, width: 18}
			for _, part := range tc.remote {
				if err := echo.remote([]byte(part)); err != nil {
					t.Fatal(err)
				}
			}
			out.Reset()
			if err := echo.input([]byte(tc.typed)); err != nil {
				t.Fatal(err)
			}
			if out.Len() != 0 {
				t.Fatalf("unexpected prediction %q", out.String())
			}
		})
	}
}

func TestSSHEchoKeepsPromptAfterTerminalReports(t *testing.T) {
	var out bytes.Buffer
	echo := sshEcho{out: &out, width: 80}
	if err := echo.remote([]byte("\rproject$ ")); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	for _, part := range []string{
		"\x1b]10;rgb:ffff",
		"/ffff/ffff\x1b",
		"\\\x1b[?1;2c\x1bP>|terminal\x1b\\\x1b[Io\x1b[<0;22;",
		"8M\x1b[<0;22;8mk\x1b[?2026;1$",
		"y\x1b[?0u!",
	} {
		if err := echo.input([]byte(part)); err != nil {
			t.Fatal(err)
		}
	}
	if got := out.String(); got != "ok!" {
		t.Fatalf("prediction after terminal reports = %q, want ok!", got)
	}
}

func TestSSHEchoKeepsPromptAtEndOfTmuxRedraw(t *testing.T) {
	var out bytes.Buffer
	echo := sshEcho{out: &out, width: 80, height: 4}
	for _, part := range []string{
		"\x1b[1;1Htrial$ \x1b[K\r\n\x1b[K\r\n",
		"\x1b[K\r\n\x1b[K\x1b[?25h\x1b[1;8H",
	} {
		if err := echo.remote([]byte(part)); err != nil {
			t.Fatal(err)
		}
	}
	out.Reset()
	if err := echo.input([]byte("\x1b[<0;22;1Ma")); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != "a" {
		t.Fatalf("prediction after redraw and mouse click = %q, want a", got)
	}
	if err := echo.remote([]byte("\x1b[H\x1b[2JPassword: ")); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := echo.input([]byte("secret")); err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 {
		t.Fatalf("unexpected prediction after fullscreen output")
	}
}

func TestSSHEchoPredictsLineEdits(t *testing.T) {
	var out bytes.Buffer
	echo := sshEcho{out: &out, width: 80}
	operations := []struct {
		input      bool
		data       string
		wantOutput string
		wantQueued int
	}{
		{false, "\r$ ", "\r$ ", 0},
		{true, "ab", "ab", 2},
		{false, "ab", "\x1b[2D\x1b[2Xab", 0},
		{true, "\x1b[", "", 0},
		{true, "D", "\x1b[1D", 1},
		{true, "X", "Xb\x1b[1D", 2},
		{false, "\b", "\x1b[1D" + "b\x1b[1X" + "\bXb\x1b[1D", 1},
		{false, "Xb\b", "\x1b[1D" + "b\x1b[1X\x1b[1D" + "Xb\b", 0},
		{true, "\x1b[C", "\x1b[1C", 1},
		{false, "\x1b[C", "\x1b[1D\x1b[C", 0},
		{true, "\x7f", "\x1b[1D\x1b[1X", 1},
		{false, "\b", "b\b\x1b[1X", 1},
		{false, "\x1b[K", "b\x1b[1D\x1b[K", 0},
		{true, "z", "z", 1},
		{false, "z", "\x1b[1D\x1b[1Xz", 0},
	}
	for _, step := range operations {
		out.Reset()
		apply := echo.remote
		if step.input {
			apply = echo.input
		}
		if err := apply([]byte(step.data)); err != nil {
			t.Fatal(err)
		}
		if got := out.String(); got != step.wantOutput {
			t.Fatalf("output for %q = %q, want %q", step.data, got, step.wantOutput)
		}
		if len(echo.pending) != step.wantQueued {
			t.Fatalf("pending after %q = %d, want %d", step.data, len(echo.pending), step.wantQueued)
		}
	}
	if got := string(echo.line); got != "$ aXz" || echo.column != len(got) {
		t.Fatalf("final line = %q, cursor = %d", got, echo.column)
	}
}

func TestSSHEchoDiscardsToStartAndKeepsPredicting(t *testing.T) {
	var out bytes.Buffer
	echo := atPrompt(t, &out, "abc")
	out.Reset()
	if err := echo.input([]byte("\x15")); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != "\x1b[3D\x1b[3X" {
		t.Fatalf("discard preview = %q", got)
	}
	if err := echo.remote([]byte("\b\b\b\x1b[K")); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := echo.input([]byte("x")); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != "x" {
		t.Fatalf("prediction after discard = %q, want x", got)
	}
}

// Bash answers Ctrl-U on a line longer than its prompt with a carriage return
// and cursor movement over the prompt. The reply can arrive in several reads.
func TestSSHEchoKeepsPromptWhenShellReturnsToColumnZero(t *testing.T) {
	var out bytes.Buffer
	echo := atPrompt(t, &out, "a long command")
	if err := echo.input([]byte("\x15x")); err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"\r", "\x1b[C\x1b[C", "\x1b[K"} {
		if err := echo.remote([]byte(part)); err != nil {
			t.Fatal(err)
		}
		if got := string(echo.preview.text[:echo.preview.length]); len(echo.pending) == 0 || got != "$ x" {
			t.Fatalf("after %q: preview = %q, pending = %d", part, got, len(echo.pending))
		}
	}
	if err := echo.remote([]byte("x")); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := echo.input([]byte("y")); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != "y" {
		t.Fatalf("prediction after discard = %q, want y", got)
	}

	// A password prompt that replaces the line must still stop the preview.
	if err := echo.remote([]byte("y\rPassword: ")); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := echo.input([]byte("secret")); err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 {
		t.Fatalf("unexpected prediction %q at a password prompt", out.String())
	}
}

func TestSSHEchoKeepsTypedTextAfterEnter(t *testing.T) {
	var out bytes.Buffer
	echo := sshEcho{out: &out, width: 80}
	if err := echo.remote([]byte("\r$ ")); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"l", "s", "\r"} {
		if err := echo.input([]byte(key)); err != nil {
			t.Fatal(err)
		}
	}
	out.Reset()
	if err := echo.remote([]byte("l")); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != "\x1b[A\x1b[4C\x1b[2D\x1b[2Xls\r\n" {
		t.Fatalf("partial echo after Enter = %q, want the whole command redrawn", got)
	}
	// Keys typed after Enter may belong to a password prompt.
	out.Reset()
	if err := echo.input([]byte("secret")); err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 {
		t.Fatalf("unexpected prediction after Enter: %q", out.String())
	}
	// They did: the prompt answers one Enter of two and the password is never
	// echoed, so wait until the remote echoes a key typed at the prompt.
	for _, step := range []struct{ remote, typed, want string }{
		{"s\r\n", "\r", ""},
		{"file\r\n$ ", "x", ""},
		{"x", "y", "y"},
	} {
		if err := echo.remote([]byte(step.remote)); err != nil {
			t.Fatal(err)
		}
		out.Reset()
		if err := echo.input([]byte(step.typed)); err != nil {
			t.Fatal(err)
		}
		if got := out.String(); got != step.want {
			t.Fatalf("prediction for %q = %q, want %q", step.typed, got, step.want)
		}
	}
}

func TestSSHEchoShowsEnterOnTheNextRow(t *testing.T) {
	for _, tc := range []struct{ name, prompt, entered, reply string }{
		{"ordinary screen", "\r$ ", "\r\n", "\x1b[A\x1b[2C\r\n$ "},
		{"tmux", "\x1b[?1049h\x1b[2;1H$ ", "\r\x1b[B", "\x1b[A\x1b[2C\r\n$ "},
		{"tmux bottom row", "\x1b[?1049h\x1b[4;1H$ ", "", "\r\n$ "},
		{"password", "\rPassword: ", "", "\r\n$ "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			echo := sshEcho{out: &out, width: 80, height: 4}
			if err := echo.remote([]byte(tc.prompt)); err != nil {
				t.Fatal(err)
			}
			out.Reset()
			if err := echo.input([]byte("\r")); err != nil {
				t.Fatal(err)
			}
			if got := out.String(); got != tc.entered {
				t.Fatalf("Enter = %q, want %q", got, tc.entered)
			}
			out.Reset()
			if err := echo.remote([]byte("\r\n$ ")); err != nil {
				t.Fatal(err)
			}
			if got := out.String(); got != tc.reply {
				t.Fatalf("reply = %q, want %q", got, tc.reply)
			}
		})
	}
}

func TestSSHEchoKeepsPredictingAfterMidLineEdits(t *testing.T) {
	var out bytes.Buffer
	echo := atPrompt(t, &out, "hello")
	for _, step := range []struct{ typed, remote string }{
		{"\x1b[D", "\b"},
		{"\x7f", "\b\x1b[1P"}, // Bash deletes in mid-line with DCH
		{"X", "\x1b[1@X"},     // and may insert with ICH.
	} {
		out.Reset()
		if err := echo.input([]byte(step.typed)); err != nil {
			t.Fatal(err)
		}
		if out.Len() == 0 {
			t.Fatalf("no prediction for %q", step.typed)
		}
		if err := echo.remote([]byte(step.remote)); err != nil {
			t.Fatal(err)
		}
		if len(echo.pending) != 0 || !echo.prompt {
			t.Fatalf("after %q: pending = %d, prompt = %v", step.remote, len(echo.pending), echo.prompt)
		}
	}
	if got := string(echo.line); got != "$ helXo" {
		t.Fatalf("line = %q", got)
	}
}

func TestSSHEchoResizeRemovesPreview(t *testing.T) {
	var out bytes.Buffer
	echo := atPrompt(t, &out, "")
	if err := echo.input([]byte("ls\r")); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	echo.resize(60, 24)
	if got := out.String(); got != "\x1b[A\x1b[4C\x1b[2D\x1b[2X" {
		t.Fatalf("resize = %q, want the unconfirmed text erased", got)
	}
}
