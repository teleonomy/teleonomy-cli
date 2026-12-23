package main

import (
	"bytes"
	"io"
	"slices"
	"strconv"
	"strings"
)

type echoSequence uint8

const (
	echoText echoSequence = iota
	echoEscape
	echoCSI
	echoString
	echoStringEnd
	echoEscapeIntermediate
)

const (
	maxEchoColumns = 512
	maxEchoAhead   = 128
)

// sshEcho draws a preview on an ordinary shell input line. OpenSSH's output
// remains authoritative. The preview fits before the right margin, so it can
// always be erased without scrolling the terminal.
type sshEcho struct {
	out          io.Writer
	width        int
	height       int
	row          int
	column       int
	line         []byte
	pending      []echoLine
	preview      echoLine
	baseline     echoLine
	saved        echoPrompt
	promptColumn int
	frame        [2 * (maxEchoColumns + 40)]byte
	sequence     echoSequence
	params       []byte
	report       [256]byte
	reportLen    int
	overflow     bool
	prompt       bool
	held         bool // No new predictions until the next prompt.
	entered      bool // The cursor is shown on the row below after Enter.
	alternate    bool
	insert       bool

	// typed holds the latest keys since Enter and enters the Enter keys that
	// no prompt has answered yet. See trusts.
	typed   [64]byte
	typedN  int
	enters  int
	trusted bool
	// tmux marks a pane's side borders with vertical lines. toEdge means the
	// remote erased this row to the right margin, so no border is on it.
	border [3]byte
	panes  bool
	toEdge bool
}

func (e *sshEcho) resize(width, height int) {
	// The terminal may already have reflowed before SIGWINCH reached us.
	// The remote redraw will reestablish the cursor and the input line.
	var frame []byte
	shown := e.shown()
	if e.entered {
		frame = e.leaveNextRow(frame)
	}
	if frame = appendEchoPaint(frame, shown, e.confirmed()); len(frame) > 0 {
		_, _ = e.out.Write(frame)
	}
	e.panes = false
	e.width = min(width, maxEchoColumns)
	e.height = height
	e.pending = e.pending[:0]
	e.resetPosition()
}

func (e *sshEcho) erase() error {
	if e.entered {
		// The command was submitted. Leave the cursor below it.
		return nil
	}
	if len(e.pending) == 0 {
		return nil
	}
	return e.paint(e.preview, e.confirmed())
}

// shown is the input line as it currently appears on the terminal.
func (e *sshEcho) shown() echoLine {
	if len(e.pending) > 0 {
		return e.preview
	}
	return e.confirmed()
}

// enterNextRow acknowledges Enter by showing the cursor on the next row. An
// ordinary screen may scroll, as it will when the shell prints its newline.
// tmux addresses rows absolutely, so its screen must never scroll here.
func (e *sshEcho) enterNextRow(data []byte) []byte {
	switch {
	case !e.alternate:
		data = append(data, "\r\n"...)
	case e.row > 0 && e.row < e.height:
		data = append(data, "\r\x1b[B"...)
	default:
		return data
	}
	e.entered = true
	return data
}

// leaveNextRow puts the cursor back where the remote output expects it.
func (e *sshEcho) leaveNextRow(data []byte) []byte {
	e.entered = false
	data = append(data, "\x1b[A"...)
	return moveEchoCursor(data, 0, e.shown().cursor)
}

func (e *sshEcho) input(data []byte) error {
	data = e.skipTerminalReports(data)
	trusted := e.trusts()
	e.remember(data)
	if len(data) == 0 || !trusted || !e.prompt || e.held || e.sequence != echoText || e.insert || e.column < e.promptColumn {
		return nil
	}
	e.trusted = true
	shown := e.shown()
	next := shown
	enter := false
	previous := len(e.pending)
	for len(data) > 0 {
		key, size := predictionKey(data)
		cursor, length := next.cursor, next.length
		if size == 0 || !next.edit(key, e.promptColumn, e.width) {
			// Keep reconciling the preview while the shell catches up with
			// Enter or another key that we cannot predict. Dropping it here
			// would erase typed text until the VM echoes it again.
			e.held = true
			if data[0] == '\r' {
				enter = true
				break
			}
			e.pending = e.pending[:previous]
			return nil
		}
		data = e.skipTerminalReports(data[size:])
		if e.held {
			e.pending = e.pending[:previous]
			return nil
		}
		if next.cursor == cursor && next.length == length {
			continue
		}
		if len(e.pending) == maxEchoAhead {
			e.held = true
			e.pending = e.pending[:previous]
			return nil
		}
		if e.pending == nil {
			e.pending = make([]echoLine, 0, maxEchoAhead)
		}
		e.pending = append(e.pending, next)
	}
	frame := e.frame[:0]
	if len(e.pending) > previous {
		frame = appendEchoPaint(frame, shown, next)
		if previous == 0 {
			e.baseline = shown
		}
		e.preview = next
	}
	if enter {
		frame = e.enterNextRow(frame)
	}
	if len(frame) == 0 {
		return nil
	}
	_, err := e.out.Write(frame)
	return err
}

// trusts tells whether typed keys edit this line. A prompt marker alone does
// not prove it: "# Enter PIN: " and a heading in vim have one too, and keys
// typed ahead may still be on their way. So the line must be a bare prompt that
// answers every Enter, or end its prompt with text the person typed, which
// shows that the remote echoes keys there.
func (e *sshEcho) trusts() bool {
	if !e.prompt || (e.panes && !e.toEdge) {
		return false
	}
	if e.trusted || len(e.pending) > 0 {
		return true
	}
	text := e.line[min(e.promptColumn, len(e.line)):]
	if len(text) == 0 {
		return e.typedN == 0 && e.enters == 0
	}
	if e.column != len(e.line) || !bytes.HasSuffix(e.typed[:e.typedN], text) {
		return false
	}
	e.enters = 0
	return true
}

func (e *sshEcho) remember(data []byte) {
	for len(data) > 0 {
		key, size := predictionKey(data)
		switch {
		case data[0] == '\r':
			e.enters++
			e.typedN = 0
		case data[0] == 0x03 || key == echoEraseToStart:
			e.typedN = 0
		case key == echoBackspace:
			e.typedN = max(0, e.typedN-1)
		default:
			if size == 0 || key < ' ' {
				key = 0 // Not text, so it matches nothing on the line.
			}
			if e.typedN == len(e.typed) {
				copy(e.typed[:], e.typed[1:])
				e.typedN--
			}
			e.typed[e.typedN] = key
			e.typedN++
		}
		data = data[max(size, 1):]
	}
}

const (
	echoLeft = iota + 1
	echoRight
	echoBackspace
	echoEraseToStart
)

func predictionKey(data []byte) (byte, int) {
	switch b := data[0]; {
	case b >= ' ' && b <= '~':
		return b, 1
	case b == 0x08 || b == 0x7f:
		return echoBackspace, 1
	case b == 0x15: // Readline unix-line-discard (Ctrl-U).
		return echoEraseToStart, 1
	case len(data) >= 3 && b == 0x1b && (data[1] == '[' || data[1] == 'O'):
		switch data[2] {
		case 'D':
			return echoLeft, 3
		case 'C':
			return echoRight, 3
		}
	}
	return 0, 0
}

type echoLine struct {
	text   [maxEchoColumns]byte
	length int
	cursor int
}

type echoPrompt struct {
	row     int
	origin  int
	line    echoLine
	trusted bool
	toEdge  bool
}

func (e *sshEcho) confirmed() echoLine {
	row := echoLine{length: len(e.line), cursor: e.column}
	copy(row.text[:], e.line)
	return row
}

func (row *echoLine) edit(key byte, origin, width int) bool {
	if row.cursor < origin || row.cursor > row.length {
		return false
	}
	switch key {
	case echoLeft:
		row.cursor = max(origin, row.cursor-1)
	case echoRight:
		row.cursor = min(row.length, row.cursor+1)
	case echoBackspace:
		if row.cursor > origin {
			copy(row.text[row.cursor-1:], row.text[row.cursor:row.length])
			row.length--
			row.cursor--
		}
	case echoEraseToStart:
		copy(row.text[origin:], row.text[row.cursor:row.length])
		row.length -= row.cursor - origin
		row.cursor = origin
	default:
		if row.length+1 >= width {
			return false
		}
		copy(row.text[row.cursor+1:], row.text[row.cursor:row.length])
		row.text[row.cursor] = key
		row.cursor++
		row.length++
	}
	return true
}

func (row *echoLine) sameText(other *echoLine) bool {
	return bytes.Equal(row.text[:row.length], other.text[:other.length])
}

func (row *echoLine) sameDisplay(other *echoLine) bool {
	return row.cursor == other.cursor && row.sameText(other)
}

func (e *sshEcho) paint(from, to echoLine) error {
	data := appendEchoPaint(e.frame[:0], from, to)
	if len(data) == 0 {
		return nil
	}
	_, err := e.out.Write(data)
	return err
}

func appendEchoPaint(data []byte, from, to echoLine) []byte {
	cursor := from.cursor
	if !from.sameText(&to) {
		col := 0
		for col < min(from.length, to.length) && from.text[col] == to.text[col] {
			col++
		}
		data = moveEchoCursor(data, cursor, col)
		data = append(data, to.text[col:to.length]...)
		cursor = to.length
		if extra := from.length - to.length; extra > 0 {
			data = appendEchoCSI(data, extra, 'X')
		}
	}
	return moveEchoCursor(data, cursor, to.cursor)
}

func moveEchoCursor(data []byte, from, to int) []byte {
	switch {
	case to < from:
		return appendEchoCSI(data, from-to, 'D')
	case to > from:
		return appendEchoCSI(data, to-from, 'C')
	default:
		return data
	}
}

func appendEchoCSI(data []byte, count int, operation byte) []byte {
	data = append(data, '\x1b', '[')
	data = strconv.AppendInt(data, int64(count), 10)
	return append(data, operation)
}

// Terminal replies, focus events, and mouse events share stdin with keys.
// They do not edit the shell input line. The relay still sends the original
// bytes to OpenSSH, and a remote redraw can invalidate the preview.
func (e *sshEcho) skipTerminalReports(data []byte) []byte {
	if previous := e.reportLen; previous > 0 {
		size := previous + copy(e.report[previous:], data)
		e.reportLen = 0
		n, more := terminalReport(e.report[:size])
		switch {
		case n > previous:
			data = data[n-previous:]
		case more && size < len(e.report):
			e.reportLen = size
			return nil
		default:
			if _, keySize := predictionKey(e.report[:size]); keySize > previous && size == previous+len(data) {
				return e.report[:size]
			}
			e.held = true
			return nil
		}
	}
	for len(data) > 0 && data[0] == 0x1b {
		n, more := terminalReport(data[:min(len(data), len(e.report))])
		if n > 0 {
			data = data[n:]
			continue
		}
		if more && len(data) < len(e.report) {
			e.reportLen = copy(e.report[:], data)
			return nil
		}
		return data
	}
	return data
}

func terminalReport(data []byte) (length int, incomplete bool) {
	if len(data) < 2 {
		return 0, true
	}
	switch data[1] {
	case '[':
		for i, b := range data[2:] {
			switch {
			case i == 0 && (b == 'I' || b == 'O'):
				return 3, false
			case b == 'c' && i > 0 && (data[2] == '?' || data[2] == '>'):
				return i + 3, false
			case b == 'R' && i > 0 && bytes.ContainsRune(data[2:i+2], ';'):
				return i + 3, false
			case (b == 'M' || b == 'm') && i > 1 && data[2] == '<' && bytes.Count(data[3:i+2], []byte{';'}) == 2:
				return i + 3, false // SGR mouse press, release, or motion.
			case b == 'u' && i > 1 && data[2] == '?':
				return i + 3, false // Keyboard protocol flags response.
			case b >= '0' && b <= '9', b == ';', i == 0 && (b == '?' || b == '>' || b == '<'):
				continue
			case b == '$' && i > 0 && data[2] != '<':
				final := i + 3
				if final == len(data) {
					return 0, true
				}
				if data[final] == 'y' {
					return final + 1, false // DECRQM response.
				}
				return 0, false
			default:
				return 0, false
			}
		}
		return 0, true
	case ']', 'P':
		for _, prefix := range [...]string{"\x1b]10;rgb:", "\x1b]11;rgb:", "\x1b]12;rgb:", "\x1bP>|"} {
			if !bytes.HasPrefix(data, []byte(prefix)) {
				if bytes.HasPrefix([]byte(prefix), data) {
					return 0, true
				}
				continue
			}
			for i, b := range data[len(prefix):] {
				if b == 0x07 && data[1] == ']' {
					return len(prefix) + i + 1, false
				}
				if b == 0x1b && len(prefix)+i+1 < len(data) && data[len(prefix)+i+1] == '\\' {
					return len(prefix) + i + 2, false
				}
			}
			return 0, true
		}
	}
	return 0, false
}

func (e *sshEcho) remote(data []byte) error {
	if len(e.pending) == 0 && !e.entered {
		if _, err := e.out.Write(data); err != nil {
			return err
		}
		e.observeOutput(data)
		return nil
	}

	// Restore the confirmed line, apply the remote bytes and add any still
	// pending edits in one terminal write. Separate writes can display an
	// intermediate state even when the VM confirms the prediction exactly.
	before := e.confirmed()
	origin := e.promptColumn
	entered, shown := e.entered, e.shown()
	frame := e.frame[:0]
	if entered {
		frame = e.leaveNextRow(frame)
	}
	frame = appendEchoPaint(frame, shown, before)
	frame = append(frame, data...)
	e.observeOutput(data)
	if e.prompt && e.sequence == echoText && !e.insert && origin == e.promptColumn &&
		len(e.line) >= origin && bytes.Equal(before.text[:origin], e.line[:origin]) {
		after := e.confirmed()
		if len(e.pending) > 0 {
			e.reconcile(after)
		}
		if len(e.pending) > 0 {
			frame = appendEchoPaint(frame, after, e.preview)
		}
		if entered && e.held {
			frame = e.enterNextRow(frame)
		}
	} else {
		e.pending = e.pending[:0]
	}
	_, err := e.out.Write(frame)
	return err
}

func (e *sshEcho) observeOutput(data []byte) {
	// When a chunk of plain output spans many lines, only its last line
	// can still be edited after the write.
	if len(e.pending) == 0 && e.sequence == echoText && len(data) > e.width && bytes.IndexByte(data, 0x1b) < 0 {
		if i := bytes.LastIndexByte(data, '\r'); i >= 0 {
			e.resetPosition()
			e.column = 0
			data = data[i+1:]
		}
	}
	for _, b := range data {
		e.observe(b)
	}
}

// Match the confirmed display against the views that were shown locally.
// A terminal update may change text and cursor position in separate reads.
func (e *sshEcho) reconcile(after echoLine) {
	if !e.baseline.sameDisplay(&after) {
		acknowledged := 0
		partial := e.baseline.sameText(&after)
		for i := range e.pending {
			candidate := &e.pending[i]
			if candidate.sameDisplay(&after) {
				acknowledged = i + 1
				break
			}
			partial = partial || candidate.sameText(&after)
		}
		switch {
		case acknowledged > 0:
			e.baseline = after
			n := copy(e.pending, e.pending[acknowledged:])
			e.pending = e.pending[:n]
		case partial:
			// The cursor move and text update can arrive separately.
		default:
			e.pending = e.pending[:0]
			e.trusted = false
		}
	}
}

// observe tracks a line whose starting column is known. Full-screen terminal
// updates and unsupported cursor operations make the next prompt start fresh.
func (e *sshEcho) observe(b byte) {
	switch e.sequence {
	case echoEscape:
		switch b {
		case '[':
			e.sequence, e.params, e.overflow = echoCSI, e.params[:0], false
		case ']', 'P', 'X', '^', '_':
			e.sequence = echoString
		case '(', ')', '*', '+', '-', '.', '/', '%', '#':
			e.sequence = echoEscapeIntermediate
			e.resetPosition()
		default:
			e.sequence = echoText
			e.resetPosition()
		}
		return
	case echoEscapeIntermediate:
		if b == '0' && e.alternate {
			e.panes = true // Line-drawing characters.
		}
		e.sequence = echoText
		return
	case echoString:
		switch b {
		case 0x07:
			e.sequence = echoText
		case 0x1b:
			e.sequence = echoStringEnd
		}
		return
	case echoStringEnd:
		if b == '\\' || b == 0x07 {
			e.sequence = echoText
		} else {
			e.sequence = echoString
		}
		return
	case echoCSI:
		switch {
		case b >= '@' && b <= '~':
			e.sequence = echoText
			if e.overflow {
				e.resetPosition()
			} else {
				e.csi(b)
			}
		case b == 0x1b:
			e.sequence = echoEscape
			e.resetPosition()
		case len(e.params) < 64:
			e.params = append(e.params, b)
		default:
			e.overflow = true
		}
		return
	}

	if b >= 0x80 {
		e.border = [3]byte{e.border[1], e.border[2], b}
		if e.alternate && (e.border == [3]byte{0xe2, 0x94, 0x82} || e.border == [3]byte{0xe2, 0x94, 0x83}) {
			e.panes = true // U+2502 or U+2503
		}
	}
	switch {
	case b == 0x1b:
		e.sequence = echoEscape
	case b == '\r':
		// Readline returns to column zero and steps over the prompt when that
		// is shorter than backspacing, such as after Ctrl-U on a long line.
		if e.prompt {
			e.column = 0
		} else {
			e.invalidateLine(0)
		}
	case b == '\n':
		e.savePrompt()
		if e.row > 0 && e.row < e.height {
			e.row++
		} else {
			e.row, e.saved.row = 0, 0
		}
		e.invalidateLine(e.column)
	case b == '\b':
		e.trackCursor(e.column - 1)
	case b >= ' ' && b <= '~':
		e.printable(b)
	case b != 0x07 && b != 0:
		e.resetPosition()
	}
}

func (e *sshEcho) csi(final byte) {
	params := string(e.params)
	switch final {
	case 'm', 'n', 'c', 'q':
	case 'H', 'f':
		row, col, _ := strings.Cut(params, ";")
		e.position(echoCoordinate(row, e.height)+1, e.csiColumn(col))
	case 'G':
		e.trackCursor(e.csiColumn(params))
	case 'C', 'D':
		distance := e.csiColumn(params) + 1
		if distance == 0 || e.column < 0 {
			e.invalidateLine(-1)
		} else if final == 'C' {
			e.trackCursor(e.column + distance)
		} else {
			e.trackCursor(e.column - distance)
		}
	case 'K':
		if (params == "" || params == "0") && e.column >= e.promptColumn && e.column <= len(e.line) {
			e.line = e.line[:e.column]
		} else {
			e.invalidateLine(e.column)
		}
		e.toEdge = params == "" || params == "0" || params == "2"
		if e.saved.row == e.row {
			e.saved.row = 0
		}
	case 'P', '@': // Readline deletes and inserts characters in mid-line.
		count := max(1, e.csiColumn(params)+1)
		if e.column < e.promptColumn || e.column < 0 || e.column > len(e.line) || e.csiColumn(params) < 0 {
			e.invalidateLine(-1)
		} else if final == 'P' {
			e.line = slices.Delete(e.line, e.column, min(len(e.line), e.column+count))
		} else if len(e.line)+count >= e.width {
			e.invalidateLine(-1)
		} else {
			e.line = slices.Insert(e.line, e.column, bytes.Repeat([]byte{' '}, count)...)
		}
	case 'J', 'X':
		e.saved.row = 0
		e.invalidateLine(e.column)
	case 'h', 'l':
		for mode := range strings.SplitSeq(strings.TrimPrefix(params, "?"), ";") {
			switch {
			case strings.HasPrefix(params, "?") && (mode == "47" || mode == "1047" || mode == "1049"):
				// tmux uses the alternate screen even when showing an ordinary
				// shell. A mode switch invalidates the old prompt.
				e.alternate, e.panes = final == 'h', false
				e.resetPosition()
			case !strings.HasPrefix(params, "?") && mode == "4":
				e.insert = final == 'h'
				e.resetPosition()
			}
		}
	default:
		e.resetPosition()
	}
}

func (e *sshEcho) csiColumn(value string) int {
	return echoCoordinate(value, e.width)
}

func echoCoordinate(value string, limit int) int {
	if value == "" || value == "0" {
		return 0
	}
	col, err := strconv.Atoi(value)
	if err != nil || col < 1 || col > limit {
		return -1
	}
	return col - 1
}

// tmux redraws the prompt and the blank rows beneath it before positioning
// the cursor back on the prompt. Keep just that line across the redraw.
func (e *sshEcho) savePrompt() {
	if e.prompt && !e.held && e.row > 0 {
		e.saved = echoPrompt{row: e.row, origin: e.promptColumn, line: e.confirmed(), trusted: e.trusted, toEdge: e.toEdge}
	}
}

func (e *sshEcho) position(row, column int) {
	if row == e.row && e.prompt && column >= e.promptColumn && column <= len(e.line) {
		e.column = column
		return
	}
	e.savePrompt()
	e.row = row
	e.invalidateLine(column)
	if row != 0 && row == e.saved.row && column >= e.saved.origin && column <= e.saved.line.length {
		e.line = append(e.line, e.saved.line.text[:e.saved.line.length]...)
		e.prompt, e.promptColumn, e.saved.row = true, e.saved.origin, 0
		e.trusted, e.toEdge = e.saved.trusted, e.saved.toEdge
	}
}

func (e *sshEcho) resetPosition() {
	e.row, e.saved.row = 0, 0
	e.invalidateLine(-1)
}

func (e *sshEcho) trackCursor(column int) {
	if column < 0 || column > len(e.line) || (!e.prompt && column < e.promptColumn) {
		e.invalidateLine(column)
		return
	}
	e.column = column
}

func (e *sshEcho) invalidateLine(column int) {
	e.column = column
	e.line = e.line[:0]
	e.prompt = false
	e.held = false
	e.trusted = false
	e.toEdge = false
	e.promptColumn = 0
}

func (e *sshEcho) printable(b byte) {
	if e.column < 0 {
		return
	}
	if e.saved.row == e.row {
		e.saved.row = 0
	}
	if e.column+1 >= e.width {
		e.invalidateLine(-1)
		return
	}
	if e.column < e.promptColumn && e.line[e.column] != b {
		// Different text is replacing the prompt itself.
		line := e.line[:e.column]
		e.invalidateLine(e.column)
		e.line = line
	}
	switch {
	case e.column < len(e.line):
		e.line[e.column] = b
	case e.column == len(e.line):
		e.line = append(e.line, b)
	}
	e.column++
	endOfPrompt := e.promptColumn == 0 && b == ' ' && len(e.line) >= 2 &&
		strings.ContainsRune("$#%", rune(e.line[len(e.line)-2]))
	if endOfPrompt || (e.prompt && b == ':') {
		prefix := strings.ToLower(string(e.line))
		e.prompt = !strings.Contains(prefix, "password") && !strings.Contains(prefix, "passphrase") &&
			!strings.Contains(prefix, "secret") && !strings.Contains(prefix, "token") && !strings.Contains(prefix, "login:")
		if endOfPrompt {
			e.enters = max(0, e.enters-1)
			e.promptColumn = e.column
		}
	}
}
