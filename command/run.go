package command

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"

	"github.com/hashicorp/go-multierror"
	"github.com/kballard/go-shellquote"
	"github.com/urfave/cli/v2"

	"github.com/peak/s5cmd/v2/parallel"
)

var runHelpTemplate = `Name:
	{{.HelpName}} - {{.Usage}}

Usage:
	{{.HelpName}} [file]

Options:
	{{range .VisibleFlags}}{{.}}
	{{end}}
Examples:
	1. Run the commands declared in "commands.txt" file in parallel
		 > s5cmd {{.HelpName}} commands.txt

	2. Read commands from standard input and execute in parallel.
		 > cat commands.txt | s5cmd {{.HelpName}}
`

func NewRunCommand() *cli.Command {
	return &cli.Command{
		Name:               "run",
		HelpName:           "run",
		Usage:              "run commands in batch",
		CustomHelpTemplate: runHelpTemplate,
		Before: func(c *cli.Context) error {
			err := validateRunCommand(c)
			if err != nil {
				printError(commandFromContext(c), c.Command.Name, err)
			}
			return err
		},
		Action: func(c *cli.Context) error {
			reader := os.Stdin
			if c.Args().Len() == 1 {
				f, err := os.Open(c.Args().First())
				if err != nil {
					printError(commandFromContext(c), c.Command.Name, err)
					return err
				}
				defer f.Close()

				reader = f
			}

			return NewRun(c, reader).Run(c.Context)
		},
	}
}

type Run struct {
	c      *cli.Context
	reader io.Reader

	// flags
	numWorkers int

	// generated is set when the input is written by s5cmd itself, where a
	// quoted argument may run over several lines. A person's run file is
	// read line by line.
	generated bool
}

func NewRun(c *cli.Context, r io.Reader) Run {
	return Run{
		c:          c,
		reader:     r,
		numWorkers: c.Int("numworkers"),
	}
}

func (r Run) Run(ctx context.Context) error {
	pm := parallel.New(r.numWorkers)
	defer pm.Close()

	waiter := parallel.NewWaiter()

	var errDoneCh = make(chan struct{})
	var merrorWaiter error
	go func() {
		defer close(errDoneCh)
		for err := range waiter.Err() {
			merrorWaiter = multierror.Append(merrorWaiter, err)
		}
	}()

	reader := NewReader(ctx, r.reader)

	var canceled error
	lineno := -1
	// pending holds the lines read so far of a generated command.
	var pending pendingCommand
	for line := range reader.Read() {
		lineno++
		// the command of this line may outlive this iteration.
		lineNumber := lineno

		fields, err := r.parseLine(&pending, line)
		if err != nil {
			return err
		}

		if len(fields) == 0 {
			continue
		}

		if fields[0] == "run" {
			err := fmt.Errorf("%q command (line: %v) is not permitted in run-mode", "run", lineno)
			printError(commandFromContext(r.c), r.c.Command.Name, err)
			continue
		}

		fn := func() error {
			subcmd := fields[0]

			cmd := AppCommand(subcmd)
			if cmd == nil {
				err := fmt.Errorf("%q command (line: %v) not found", subcmd, lineNumber)
				printError(commandFromContext(r.c), r.c.Command.Name, err)
				return nil
			}

			flagset := flag.NewFlagSet(subcmd, flag.ExitOnError)
			if err := flagset.Parse(fields); err != nil {
				printError(commandFromContext(r.c), r.c.Command.Name, err)
				return nil
			}

			ctx := cli.NewContext(app, flagset, r.c)
			return cmd.Run(ctx)
		}

		if !pm.RunContext(ctx, fn, waiter) {
			canceled = ctx.Err()
			break
		}
	}

	waiter.Wait()
	<-errDoneCh

	// the input ended inside an argument. Nothing to report when we stopped
	// reading on purpose.
	var rejected error
	if pending.open && canceled == nil {
		rejected = shellquote.UnterminatedSingleQuoteError
		printError(commandFromContext(r.c), r.c.Command.Name, rejected)
	}

	if reader.Err() != nil {
		printError(commandFromContext(r.c), r.c.Command.Name, reader.Err())
	}

	return multierror.Append(merrorWaiter, rejected, reader.Err(), canceled).ErrorOrNil()
}

// splitCommand splits a command line into its arguments.
var splitCommand = shellquote.Split

// pendingCommand is a generated command that goes on in the next line.
type pendingCommand struct {
	text strings.Builder
	// open is set while the lines read so far end inside a single quoted
	// argument.
	open bool
}

// parseLine returns the arguments of the command that ends with line. It
// returns none for empty lines, comments, and lines of a command that is not
// complete yet. The quotes are followed line by line and the command is split
// once, when it is complete: its length is chosen by whoever named the objects.
func (r Run) parseLine(pending *pendingCommand, line string) ([]string, error) {
	continued := pending.open

	// inside a command, an empty line or a "#" is part of an argument.
	if !continued {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			return nil, nil
		}
	}

	if r.generated && openSingleQuote(line, continued) {
		pending.text.WriteString(line)
		pending.open = true
		return nil, nil
	}

	if continued {
		pending.text.WriteString(line)
		line = pending.text.String()
		pending.text.Reset()
		pending.open = false
	}

	return splitCommand(strings.TrimSpace(line))
}

// openSingleQuote reports whether a single quote is open at the end of line.
// open says whether one was open at its start. It follows the rules of
// shellquote.Split.
func openSingleQuote(line string, open bool) bool {
	var quote byte
	if open {
		quote = '\''
	}
	for i := 0; i < len(line); i++ {
		switch c := line[i]; {
		case c == '\\' && quote != '\'':
			i++ // the next byte does not open or close anything
		case quote == 0 && (c == '\'' || c == '"'):
			quote = c
		case c == quote:
			quote = 0
		}
	}
	return quote == '\''
}

// Reader is a cancelable reader.
type Reader struct {
	*bufio.Reader
	// mu guards err, which Err can ask for while read is still running.
	mu     sync.Mutex
	err    error
	linech chan string
	ctx    context.Context
}

// NewReader creates a new reader with cancellation.
func NewReader(ctx context.Context, r io.Reader) *Reader {
	reader := &Reader{
		ctx:    ctx,
		Reader: bufio.NewReader(r),
		linech: make(chan string),
	}

	go reader.read()
	return reader
}

// read reads lines from the underlying reader.
func (r *Reader) read() {
	defer close(r.linech)

	for {
		select {
		case <-r.ctx.Done():
			r.setErr(r.ctx.Err())
			return
		default:
			// If ReadString encounters an error before finding a delimiter,
			// it returns the data read before the error and the error itself (often io.EOF).
			line, err := r.ReadString('\n')
			if line != "" {
				select {
				case r.linech <- line:
				case <-r.ctx.Done():
					r.setErr(r.ctx.Err())
					return
				}
			}
			if err != nil {
				if err == io.EOF {
					if errors.Is(r.ctx.Err(), context.Canceled) {
						r.setErr(r.ctx.Err())
					}
					return
				}
				r.setErr(multierror.Append(r.Err(), err))
			}
		}
	}
}

func (r *Reader) setErr(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.err = err
}

// Read returns read-only channel to consume lines.
func (r *Reader) Read() <-chan string {
	return r.linech
}

// Err returns encountered errors, if any.
func (r *Reader) Err() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.err
}

func validateRunCommand(c *cli.Context) error {
	if c.Args().Len() > 1 {
		return fmt.Errorf("expected only 1 file")
	}
	return nil
}
