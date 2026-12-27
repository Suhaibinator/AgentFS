package shell

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"

	"github.com/Suhaibinator/AgentFS/vfs"
)

func textCommands() map[string]Command {
	return map[string]Command{
		"cat": catCommand, "head": headCommand, "tail": tailCommand, "cut": cutCommand,
		"grep": grepCommand, "rg": rgCommand, "wc": wcCommand, "diff": diffCommand,
		"nl": nlCommand, "xargs": xargsCommand,
		"sort": sortCommand, "uniq": uniqCommand, "echo": echoCommand, "seq": seqCommand,
		"true":  func(context.Context, *Call) error { return nil },
		"false": func(context.Context, *Call) error { return Exit(1) },
	}
}

// Open each operand in order, using stdin for "-" or an empty list.
func readTextInputs(ctx context.Context, c *Call, paths []string, command string, read func(string, io.Reader) error) error {
	return readTextOperands(ctx, c, paths, command, func(in textOperand) error {
		return read(in.name, in.reader)
	}, nil)
}

type textOperand struct {
	name   string
	reader io.Reader
	path   string // resolved path for a named file, empty for standard input
	data   []byte // contents when the named file was opened
}

func readTextOperands(ctx context.Context, c *Call, paths []string, command string, read func(textOperand) error, unreadable func(string, error) error) error {
	if len(paths) == 0 {
		paths = []string{"-"}
	}
	stdin := c.Stdin
	var status error
	for _, name := range paths {
		if err := ctx.Err(); err != nil {
			return err
		}
		in := textOperand{name: name}
		var err error
		if name != "-" {
			in.path, in.data, err = readResolvedTextFile(ctx, c.FS, name)
			in.reader = bytes.NewBuffer(in.data)
		} else if _, directory := stdin.(directoryInput); directory {
			err = syscall.EISDIR
		} else {
			if stdin == nil {
				stdin = strings.NewReader("")
			}
			stdin = bufio.NewReader(stdin)
			in.reader = stdin
		}
		if err != nil {
			if ctx.Err() != nil || isLimitError(err) {
				return err
			}
			// sort and uniq stop at the first unreadable input.
			if command == "sort" || command == "uniq" {
				return c.fileDiagnostic(command, name, err)
			}
			if unreadable != nil {
				if err := unreadable(name, err); err != nil {
					return err
				}
			} else if err := reportTextOperand(c, command, c.fileDiagnostic(command, name, err)); err != nil {
				return err
			}
			status = Exit(1)
			continue
		}
		if err := read(in); err != nil {
			return err
		}
	}
	return status
}

func reportTextOperand(c *Call, command string, err error) error {
	// GNU error() flushes stdout even when stderr goes to a different
	// descriptor. A later operand can observe those bytes.
	if out, ok := c.Stdout.(*bufferedUtilityOutput); ok {
		if err := out.Flush(); err != nil {
			return err
		}
	}
	if c.Stderr == nil {
		return nil
	}
	_, writeErr := fmt.Fprintf(c.Stderr, "%s: %v\n", command, err)
	return writeErr
}

func textLines(ctx context.Context, r io.Reader, visit func(string) error) error {
	buffer := bufio.NewReader(r)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		line, err := buffer.ReadString('\n')
		if len(line) > 0 {
			if visitErr := visit(line); visitErr != nil {
				return visitErr
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func writeText(w io.Writer, s string) error {
	n, err := io.WriteString(w, s)
	if err == nil && n != len(s) {
		return io.ErrShortWrite
	}
	return err
}

// echoCommand consumes leading option words and applies the last of -e and -E.
func echoCommand(ctx context.Context, c *Call) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	args := c.Args
	newline, escapes := true, false
	for len(args) > 0 && len(args[0]) > 1 && args[0][0] == '-' && strings.Trim(args[0][1:], "neE") == "" {
		for _, option := range args[0][1:] {
			switch option {
			case 'n':
				newline = false
			case 'e':
				escapes = true
			case 'E':
				escapes = false
			}
		}
		args = args[1:]
	}
	text := strings.Join(args, " ")
	if escapes {
		var stop bool
		text, stop = echoEscapes(text)
		newline = newline && !stop
	}
	if newline {
		text += "\n"
	}
	return writeText(c.Stdout, text)
}

// echoEscapes expands the escapes of bash's echo -e. It reports whether \c
// ended the output.
func echoEscapes(s string) (string, bool) {
	var out strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' || i+1 == len(s) {
			out.WriteByte(s[i])
			continue
		}
		i++
		if simple, ok := map[byte]byte{'a': '\a', 'b': '\b', 'e': 0x1b, 'E': 0x1b, 'f': '\f', 'n': '\n', 'r': '\r', 't': '\t', 'v': '\v', '\\': '\\'}[s[i]]; ok {
			out.WriteByte(simple)
			continue
		}
		// digits reads up to limit digits in base after the escape letter.
		digits := func(limit, base int) (uint64, int) {
			end := i + 1
			for end < len(s) && end-i-1 < limit {
				if _, err := strconv.ParseUint(s[end:end+1], base, 8); err != nil {
					break
				}
				end++
			}
			value, _ := strconv.ParseUint(s[i+1:end], base, 32)
			return value, end - i - 1
		}
		switch s[i] {
		case 'c':
			return out.String(), true
		case '0':
			value, n := digits(3, 8)
			out.WriteByte(byte(value))
			i += n
		case 'x':
			value, n := digits(2, 16)
			if n == 0 {
				out.WriteString("\\x")
				continue
			}
			out.WriteByte(byte(value))
			i += n
		case 'u', 'U':
			width := 4
			if s[i] == 'U' {
				width = 8
			}
			value, n := digits(width, 16)
			if n == 0 {
				out.WriteByte('\\')
				out.WriteByte(s[i])
				continue
			}
			out.WriteRune(rune(value))
			i += n
		default:
			out.WriteByte('\\')
			out.WriteByte(s[i])
		}
	}
	return out.String(), false
}

func catCommand(ctx context.Context, c *Call) error {
	flags, args, err := textFlags(c.Args, "n")
	if err != nil {
		return err
	}
	output := outputRedirect(c.Stdout)
	conflict := false
	lineNumber := 0
	atLineStart := true
	err = readTextOperands(ctx, c, args, "cat", func(in textOperand) error {
		if output != nil && catOverlaps(c.Stdin, in, output) {
			conflict = true
			return reportTextOperand(c, "cat", fmt.Errorf("%s: input file is output file", c.quoteOperand(in.name)))
		}
		if flags == "" {
			_, err := io.Copy(c.Stdout, textContextReader{ctx, in.reader})
			return err
		}
		return textLines(ctx, in.reader, func(line string) error {
			if atLineStart {
				lineNumber++
				line = fmt.Sprintf("%6d\t%s", lineNumber, line)
			}
			atLineStart = strings.HasSuffix(line, "\n")
			return writeText(c.Stdout, line)
		})
	}, nil)
	if err == nil && conflict {
		return Exit(1)
	}
	return err
}

// GNU cat rejects copying unread bytes into the same file if the writer
// would run ahead of the reader. A truncated or exhausted input is safe.
func catOverlaps(stdin io.Reader, in textOperand, output *redirectWriter) bool {
	if in.name == "-" {
		input, ok := stdin.(*fileInput)
		if !ok || input.file != output.file || input.Len() == 0 {
			return false
		}
		pos, _ := input.Seek(0, io.SeekCurrent)
		return output.append || int64(output.offset) > pos
	}
	return len(in.data) > 0 && in.path == output.file.path && (output.append || output.offset > 0)
}

type textContextReader struct {
	ctx context.Context
	io.Reader
}

func (r textContextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}

func lineCountArgs(args []string, tail bool) (int, bool, []string, error) {
	count := 10
	fromStart := !tail
	argc := len(args)
	var paths []string
	for len(args) > 0 {
		arg := args[0]
		args = args[1:]
		if arg == "--" {
			paths = append(paths, args...)
			break
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			paths = append(paths, arg)
			continue
		}
		value := strings.TrimPrefix(arg, "-")
		switch {
		case arg == "-n" || arg == "--lines":
			if len(args) == 0 {
				return 0, false, nil, usageErrorf("%s requires a line count", arg)
			}
			value = args[0]
			args = args[1:]
		case strings.HasPrefix(arg, "--lines="):
			value = strings.TrimPrefix(arg, "--lines=")
		case strings.HasPrefix(arg, "-n"):
			value = strings.TrimPrefix(arg, "-n")
		default:
			if arg[1] < '0' || arg[1] > '9' {
				return 0, false, nil, usageErrorf("unsupported option %q", arg)
			}
			if tail {
				// Valid obsolete tail forms were converted to -n already.
				return 0, false, nil, fmt.Errorf("option used in invalid context -- %c", arg[1])
			}
			if len(args) != argc-1 {
				return 0, false, nil, fmt.Errorf("invalid trailing option -- %c\nTry 'head --help' for more information.", arg[1])
			}
			value = strings.TrimRight(value, "l")
		}
		if tail {
			// GNU tail remembers a leading + across later -n options.
			fromStart = fromStart || strings.HasPrefix(value, "+")
		} else {
			fromStart = !strings.HasPrefix(value, "-")
		}
		digits := value
		if strings.HasPrefix(value, "+") || strings.HasPrefix(value, "-") {
			digits = digits[1:]
		}
		n, err := strconv.ParseUint(digits, 10, 64)
		if err != nil && (!errors.Is(err, strconv.ErrRange) || strings.Trim(digits, "0123456789") != "") {
			return 0, false, nil, usageErrorf("invalid line count %q", value)
		}
		// GNU head treats an omitted count saturated at UINTMAX_MAX
		// as zero lines requested, without consuming even a pipe.
		if !tail && !fromStart && n == math.MaxUint64 {
			count, fromStart = 0, true
		} else {
			count = int(min(n, math.MaxInt))
		}
	}
	return count, fromStart, paths, nil
}

// lineWindow stores the last limit lines. Grow only as input arrives, even
// when a requested count is larger than the maximum integer.
type lineWindow struct {
	limit int
	lines []string
	next  int
}

// push returns the line that just fell out of the window, if any.
func (w *lineWindow) push(line string) string {
	if w.limit == 0 {
		return line
	}
	if len(w.lines) < w.limit {
		w.lines = append(w.lines, line)
		return ""
	}
	old := w.lines[w.next]
	w.lines[w.next] = line
	w.next = (w.next + 1) % w.limit
	return old
}

func lineFileHeader(c *Call, name string, paths []string, index int) error {
	if len(paths) <= 1 {
		return nil
	}
	if index != 0 {
		if err := writeText(c.Stdout, "\n"); err != nil {
			return err
		}
	}
	if name == "-" {
		name = "standard input"
	}
	return writeText(c.Stdout, fmt.Sprintf("==> %s <==\n", name))
}

type lineReadMode int

const (
	readLines      lineReadMode = iota
	readHeadBlocks              // head can read its own output on subsequent reads.
	openOnly                    // head -n 0 prints headers without reading.
	copyFromStart               // tail -n +0 and +1 fail immediately on a read error.
)

// A directory operand opens successfully but fails when read, so it gets a
// header. An operand that fails to open gets no header.
func lineInputs(ctx context.Context, c *Call, paths []string, command string, mode lineReadMode, read func(io.Reader) error) error {
	if len(paths) == 0 {
		paths = []string{"-"}
	}
	output := outputRedirect(c.Stdout)
	var status error
	index := 0
	for _, name := range paths {
		if err := ctx.Err(); err != nil {
			return err
		}
		input := c.Stdin
		_, directory := input.(directoryInput)
		var path string
		var data []byte
		if name != "-" {
			var err error
			path, data, err = readResolvedTextFile(ctx, c.FS, name)
			directory = errors.Is(err, syscall.EISDIR)
			if err != nil && !directory {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if err := reportTextOperand(c, command, c.fileDiagnostic(command, name, err)); err != nil {
					return err
				}
				status = Exit(1)
				continue
			}
		} else if input == nil {
			input = strings.NewReader("")
		}
		if err := lineFileHeader(c, name, paths, index); err != nil {
			return err
		}
		index++
		if mode == openOnly {
			continue
		}
		if directory {
			if name == "-" {
				name = "standard input"
			}
			if err := reportTextOperand(c, command, fmt.Errorf("error reading %s: Is a directory", c.quotePath(name))); err != nil {
				return err
			}
			status = Exit(1)
			if mode == copyFromStart {
				return status
			}
			continue
		}
		if output != nil && path != "" && path == output.file.path {
			// The header may just have flushed a block to this file.
			// A named head operand can also read subsequent writes,
			// at an offset independent of any redirected stdin.
			if output.file.dirty {
				data = output.file.data
			}
			if mode == readHeadBlocks {
				file := output.file.openInput(data)
				err := read(file)
				c.shell.files.closeInput(file)
				if err != nil {
					return err
				}
				continue
			}
		}
		if name != "-" {
			input = bytes.NewReader(data)
		}
		if mode == copyFromStart {
			if _, err := io.Copy(c.Stdout, textContextReader{ctx, input}); err != nil {
				return err
			}
		} else if err := read(input); err != nil {
			return err
		}
	}
	return status
}

const (
	linuxFileBlock = 4 << 10 // Page and filesystem block size on the Linux reference.
	headReadSize   = 8 << 10
)

// GNU head, grep, sed and uniq pass blocks to fwrite. Its first write and writes that
// overflow the stdio buffer publish whole blocks, keeping any trailing
// bytes private. A later write that just fills the buffer stays pending.
func writeGNUBlock(w io.Writer, block []byte, first bool) error {
	if out, ok := w.(*bufferedUtilityOutput); ok && (first || len(block) > out.Available()) {
		n := len(block) - (out.Buffered()+len(block))%out.Size()
		if n > 0 {
			if _, err := out.Write(block[:n]); err != nil {
				return err
			}
			if err := out.Flush(); err != nil {
				return err
			}
			block = block[n:]
		}
	}
	if len(block) == 0 {
		return nil
	}
	n, err := w.Write(block)
	if err == nil && n != len(block) {
		return io.ErrShortWrite
	}
	return err
}

func headCommand(ctx context.Context, c *Call) error {
	count, fromStart, paths, err := lineCountArgs(c.Args, false)
	if err != nil {
		return err
	}
	if !fromStart && count > 0 {
		return lineInputs(ctx, c, paths, "head", readLines, func(r io.Reader) error {
			last := lineWindow{limit: count}
			var omitted int64
			printed := false
			input := r
			if file, ok := r.(*fileInput); ok {
				// GNU head locates the suffix in the original file before
				// copying the prefix, even if stdout appends to that file.
				input = io.LimitReader(file, int64(file.Len()))
			}
			if err := textLines(ctx, input, func(line string) error {
				out := last.push(line)
				omitted += int64(len(line) - len(out))
				if out == "" {
					return nil
				}
				printed = true
				return writeText(c.Stdout, out)
			}); err != nil {
				return err
			}
			// Above one filesystem block GNU head scans backwards. If
			// there is no prefix to copy, the descriptor stays just after
			// the first read block relative to the initial position.
			if file := sharedInputSeeker(r); !printed && omitted > 0 && file != nil {
				if end, err := file.Seek(0, io.SeekCurrent); err == nil && end > linuxFileBlock {
					omitted = max(0, omitted-headReadSize)
				}
			}
			restoreReadAhead(r, omitted)
			return nil
		})
	}
	if fromStart && count == 0 {
		return lineInputs(ctx, c, paths, "head", openOnly, nil)
	}
	first := len(paths) <= 1 // Multiple files start with a header.
	var buf [headReadSize]byte
	return lineInputs(ctx, c, paths, "head", readHeadBlocks, func(r io.Reader) error {
		remaining := count
		if !fromStart {
			// With -n -0, head copies small inputs as it reads. Above a
			// filesystem block it copies only the initial file contents.
			remaining = math.MaxInt
			if file, ok := r.(*fileInput); ok && file.Size() > linuxFileBlock {
				r = io.LimitReader(file, int64(file.Len()))
			}
		}
		input := textContextReader{ctx, r}
		for {
			n, err := input.Read(buf[:])
			block := buf[:n]
			for i, b := range block {
				if b != '\n' {
					continue
				}
				remaining--
				if remaining == 0 {
					block = block[:i+1]
					// Repeated "-" operands share this offset. Pipes
					// cannot return the unprinted suffix.
					restoreReadAhead(r, int64(n-len(block)))
					break
				}
			}
			if err := writeGNUBlock(c.Stdout, block, first); err != nil {
				return err
			}
			first = false
			if remaining == 0 || err == io.EOF {
				return nil
			}
			if err != nil {
				return err
			}
		}
	})
}

// GNU tail accepts a leading +N or -N only before at most one file
// operand. A lone "-" is stdin, and "--" ends option processing.
var tailObsoleteOffset = regexp.MustCompile(`^([+-][0-9]+)([bcl]?)(f?)$`)

func tailOffsetArgs(args []string) ([]string, error) {
	if len(args) == 0 {
		return args, nil
	}
	match := tailObsoleteOffset.FindStringSubmatch(args[0])
	if match == nil {
		return args, nil
	}
	paths := args[1:]
	if len(paths) > 0 && paths[0] == "--" {
		paths = paths[1:]
	} else if len(paths) > 0 && paths[0] != "-" && strings.HasPrefix(paths[0], "-") {
		return args, nil
	}
	if len(paths) > 1 {
		return args, nil
	}
	if match[2] == "b" || match[2] == "c" || match[3] != "" {
		return nil, usageErrorf("unsupported obsolete option %q. Use tail -n +N for a line offset", args[0])
	}
	return append([]string{"-n", match[1], "--"}, paths...), nil
}

func tailCommand(ctx context.Context, c *Call) error {
	args, err := tailOffsetArgs(c.Args)
	if err != nil {
		return err
	}
	count, fromStart, paths, err := lineCountArgs(args, true)
	if err != nil {
		return err
	}
	if count == 0 && !fromStart {
		// GNU tail exits before opening any inputs or printing headers.
		return nil
	}
	if fromStart && count <= 1 {
		return lineInputs(ctx, c, paths, "tail", copyFromStart, nil)
	}
	return lineInputs(ctx, c, paths, "tail", readLines, func(r io.Reader) error {
		if fromStart {
			skip := count - 1
			return textLines(ctx, r, func(line string) error {
				if skip > 0 {
					skip--
					return nil
				}
				return writeText(c.Stdout, line)
			})
		}
		last := lineWindow{limit: count}
		if err := textLines(ctx, r, func(line string) error {
			last.push(line)
			return nil
		}); err != nil {
			return err
		}
		for i := range last.lines {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := writeText(c.Stdout, last.lines[(last.next+i)%len(last.lines)]); err != nil {
				return err
			}
		}
		return nil
	})
}

type wordCounts struct {
	lines, words, bytes, chars int
}

func (counts *wordCounts) add(other wordCounts) {
	counts.lines += other.lines
	counts.words += other.words
	counts.bytes += other.bytes
	counts.chars += other.chars
}

// An inherited host file has the same count and padding rules as a
// redirected file. Seekability alone does not make a stream a regular file.
func wcRegularInput(stdin io.Reader) (io.Seeker, int64) {
	switch input := stdin.(type) {
	case *fileInput:
		return input, input.Size()
	case *scriptInput:
		if file, ok := input.reader().(interface {
			io.Seeker
			Stat() (fs.FileInfo, error)
		}); ok {
			if info, err := file.Stat(); err == nil && info.Mode().IsRegular() {
				return file, info.Size()
			}
		}
	}
	return nil, 0
}

// Coreutils 9.7 double-checks the end of a page-aligned file by reading
// its last partial chunk. It advances relative to the shared offset but
// credits only the distance to the chunk boundary. After a prior command
// read some bytes this can differ from counting the same input in a pipe.
func wcSeekBytes(file io.Seeker, size int64) int {
	if size == 0 || size%linuxFileBlock != 0 {
		return 0
	}
	chunk := int64(linuxFileBlock + 1)
	boundary := size / chunk * chunk
	start, err := file.Seek(0, io.SeekCurrent)
	if err != nil || start >= boundary {
		return 0
	}
	if _, err := file.Seek(boundary, io.SeekCurrent); err != nil {
		return 0
	}
	return int(boundary - start)
}

func wcCommand(ctx context.Context, c *Call) error {
	flags, paths, err := textFlags(c.Args, "lwcm")
	if err != nil {
		return err
	}
	if len(flags) == 0 {
		flags = "lwc"
	}
	// GNU wc chooses one column width from the aggregate regular file
	// sizes. The VFS can supply entries without a size, so retain counts
	// and diagnostics in operand order to avoid reading any input twice.
	type row struct {
		name       string
		counts     wordCounts
		diagnostic error
	}
	var rows []row
	var total wordCounts
	var regularSize int64
	const streamWidth = 7 // Minimum width when an operand lacks a regular size.
	width := 1
	var env map[string]string
	if c.FS != nil {
		env = c.FS.State.Env
	}
	countWords := strings.ContainsRune(flags, 'w')
	countChars := strings.ContainsRune(flags, 'm')
	bytesOnly := !countWords && !strings.ContainsRune(flags, 'l') && !(countChars && usesUTF8Locale(env))
	err = readTextOperands(ctx, c, paths, "wc", func(in textOperand) error {
		name := in.name
		var skipped int
		switch {
		case name == "-":
			if file, size := wcRegularInput(c.Stdin); file != nil {
				regularSize += size
				if bytesOnly {
					skipped = wcSeekBytes(file, size)
				}
			} else {
				width = streamWidth
			}
		case in.path == vfs.NullDevice:
			width = streamWidth
		default:
			regularSize += int64(len(in.data))
		}
		counts, err := countText(ctx, in.reader, countWords, countChars, env)
		if err != nil {
			return err
		}
		counts.bytes += skipped
		counts.chars += skipped
		total.add(counts)
		if len(paths) == 0 {
			name = ""
		}
		rows = append(rows, row{name: name, counts: counts})
		return nil
	}, func(name string, readErr error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(readErr, syscall.EISDIR) {
			width = streamWidth
			if len(paths) == 0 {
				rows = append(rows, row{})
				name = "standard input"
			} else {
				rows = append(rows, row{name: name})
			}
		}
		rows = append(rows, row{diagnostic: c.fileDiagnostic("wc", name, readErr)})
		return nil
	})
	if err != nil && err != Exit(1) {
		return err
	}
	if len(paths) > 1 {
		rows = append(rows, row{name: "total", counts: total})
	}
	width = max(width, len(strconv.FormatInt(regularSize, 10)))
	// One count from one input is never padded, even with duplicate flags.
	if len(paths) <= 1 && strings.Trim(flags, flags[:1]) == "" {
		width = 1
	}
	for _, row := range rows {
		if err := ctx.Err(); err != nil {
			return err
		}
		if row.diagnostic != nil {
			if e := reportTextOperand(c, "wc", row.diagnostic); e != nil {
				return e
			}
			continue
		}
		var fields []string
		for _, column := range []struct {
			flag rune
			n    int
		}{{'l', row.counts.lines}, {'w', row.counts.words}, {'m', row.counts.chars}, {'c', row.counts.bytes}} {
			if strings.ContainsRune(flags, column.flag) {
				fields = append(fields, fmt.Sprintf("%*d", width, column.n))
			}
		}
		if row.name != "" {
			fields = append(fields, row.name)
		}
		if e := writeText(c.Stdout, strings.Join(fields, " ")+"\n"); e != nil {
			return e
		}
	}
	return err
}

// GNU wc treats four additional characters as whitespace unless the
// virtual environment requests POSIX behavior. U+0085 is never whitespace
// in the reference locale. In the C locale these tests apply to bytes.
func wcSpace(r rune, posix bool) bool {
	switch r {
	case '\u0085':
		return false
	case '\u00a0', '\u2007', '\u202f', '\u2060':
		return !posix
	default:
		return unicode.IsSpace(r)
	}
}

func countText(ctx context.Context, r io.Reader, countWords, countChars bool, env map[string]string) (wordCounts, error) {
	var counts wordCounts
	multibyte := usesUTF8Locale(env)
	_, posix := env["POSIXLY_CORRECT"]
	if !countWords && !(countChars && multibyte) {
		var buffer [32 * 1024]byte
		for {
			n, err := (textContextReader{ctx, r}).Read(buffer[:])
			counts.bytes += n
			counts.lines += bytes.Count(buffer[:n], []byte{'\n'})
			if err == io.EOF {
				counts.chars = counts.bytes
				return counts, nil
			}
			if err != nil {
				return counts, err
			}
		}
	}
	err := textLines(ctx, r, func(line string) error {
		if strings.HasSuffix(line, "\n") {
			counts.lines++
		}
		counts.bytes += len(line)
		inWord := false
		for line != "" {
			r, width := decodePOSIXRune(line, !multibyte)
			line = line[width:]
			// An encoded replacement character has width three.
			// A width-one error counts towards words but not characters.
			if countChars && (r != utf8.RuneError || width != 1) {
				counts.chars++
			}
			if countWords {
				if wcSpace(r, posix) {
					inWord = false
				} else if !inWord {
					counts.words++
					inWord = true
				}
			}
		}
		return nil
	})
	return counts, err
}

func textFlags(args []string, allowed string) (string, []string, error) {
	var flags strings.Builder
	var paths []string
	for i, arg := range args {
		if arg == "--" {
			paths = append(paths, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			paths = append(paths, arg)
			continue
		}
		for _, flag := range arg[1:] {
			if !strings.ContainsRune(allowed, flag) {
				return "", nil, usageErrorf("unsupported option %q", arg)
			}
			flags.WriteRune(flag)
		}
	}
	return flags.String(), paths, nil
}

func sortCommand(ctx context.Context, c *Call) error {
	flags, paths, err := textFlags(c.Args, "rnu")
	if err != nil {
		return err
	}
	type sortLine struct {
		line string
		key  decimalSortKey
	}
	var lines []sortLine
	numeric := strings.ContainsRune(flags, 'n')
	err = readTextInputs(ctx, c, paths, "sort", func(_ string, r io.Reader) error {
		return textLines(ctx, r, func(line string) error {
			entry := sortLine{line: strings.TrimSuffix(line, "\n")}
			if numeric {
				entry.key = parseDecimalSortKey(entry.line)
			}
			lines = append(lines, entry)
			return nil
		})
	})
	if err != nil {
		// sort reads every input before writing, so an unreadable operand
		// produces no output and the trouble status 2 in GNU and BSD.
		if ctx.Err() != nil || errors.Is(err, ErrIntermediateLimit) {
			return err
		}
		if err := writeText(c.Stderr, fmt.Sprintf("sort: %v\n", err)); err != nil {
			return err
		}
		return Exit(2)
	}
	reverse := strings.ContainsRune(flags, 'r')
	unique := strings.ContainsRune(flags, 'u')
	sort.SliceStable(lines, func(i, j int) bool {
		if reverse {
			i, j = j, i
		}
		if numeric && lines[i].key != lines[j].key {
			return compareDecimalSortKey(lines[i].key, lines[j].key) < 0
		}
		return !(numeric && unique) && lines[i].line < lines[j].line
	})
	for i, entry := range lines {
		if err := ctx.Err(); err != nil {
			return err
		}
		if unique && i > 0 && (entry.line == lines[i-1].line || (numeric && entry.key == lines[i-1].key)) {
			continue
		}
		if err := writeText(c.Stdout, entry.line+"\n"); err != nil {
			return err
		}
	}
	return nil
}

// A C-locale sort -n key is the leading decimal number. Comparing digit
// strings preserves precision for arbitrarily long numbers.
type decimalSortKey struct {
	negative          bool
	integer, fraction string
}

func parseDecimalSortKey(line string) decimalSortKey {
	value := strings.TrimLeft(line, " \t")
	magnitude, negative := strings.CutPrefix(value, "-")
	integer, rest := decimalDigits(magnitude)
	var fraction string
	if afterPoint, ok := strings.CutPrefix(rest, "."); ok {
		fraction, _ = decimalDigits(afterPoint)
	}
	integer = strings.TrimLeft(integer, "0")
	fraction = strings.TrimRight(fraction, "0")
	return decimalSortKey{negative && (integer != "" || fraction != ""), integer, fraction}
}

func decimalDigits(value string) (digits, rest string) {
	i := 0
	for i < len(value) && value[i] >= '0' && value[i] <= '9' {
		i++
	}
	return value[:i], value[i:]
}

func compareDecimalSortKey(a, b decimalSortKey) int {
	if a.negative != b.negative {
		if a.negative {
			return -1
		}
		return 1
	}
	if a.negative {
		a, b = b, a
	}
	if order := cmp.Compare(len(a.integer), len(b.integer)); order != 0 {
		return order
	}
	if order := strings.Compare(a.integer, b.integer); order != 0 {
		return order
	}
	return strings.Compare(a.fraction, b.fraction)
}

func uniqCommand(ctx context.Context, c *Call) error {
	flags, paths, err := textFlags(c.Args, "cdu")
	if err != nil {
		return err
	}
	if len(paths) > 1 {
		return usageErrorf("expected at most one input file")
	}
	firstOutput := true
	var previous string
	count := 0
	flush := func() error {
		if count == 0 || (count == 1 && strings.ContainsRune(flags, 'd')) || (count > 1 && strings.ContainsRune(flags, 'u')) {
			return nil
		}
		prefix := ""
		if strings.ContainsRune(flags, 'c') {
			prefix = fmt.Sprintf("%7d ", count)
		}
		if out, ok := c.Stdout.(*bufferedUtilityOutput); ok {
			// GNU uniq prints the count before passing the complete
			// record, including its terminator, to fwrite.
			if prefix != "" {
				if err := writeText(out, prefix); err != nil {
					return err
				}
				firstOutput = false
			}
			err := writeGNUBlock(out, []byte(previous+"\n"), firstOutput)
			firstOutput = false
			return err
		}
		return writeText(c.Stdout, prefix+previous+"\n")
	}
	err = readTextOperands(ctx, c, paths, "uniq", func(in textOperand) error {
		// A named input has its own position but can read blocks
		// appended to the same file during this invocation.
		if out := outputRedirect(c.Stdout); out != nil && in.path != "" && in.path == out.file.path {
			file := out.file.openInput(in.data)
			defer c.shell.files.closeInput(file)
			in.reader = file
		}
		return textLines(ctx, in.reader, func(line string) error {
			line = strings.TrimSuffix(line, "\n")
			if count > 0 && line == previous {
				count++
				return nil
			}
			if flags != "" {
				if err := flush(); err != nil {
					return err
				}
			}
			previous, count = line, 1
			// Plain uniq can emit the first member of each run at once.
			// The other modes need its count before deciding what to print.
			if flags == "" {
				return flush()
			}
			return nil
		})
	}, nil)
	if err == nil && flags != "" {
		err = flush()
	}
	return err
}
