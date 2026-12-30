package command

import (
	"errors"
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/kballard/go-shellquote"
)

// A command that runs over many lines, because names hold line breaks, is
// parsed once, not again from the start at every line.
func TestRunParsesContinuedCommandOnce(t *testing.T) {
	var calls, parsed int
	split := splitCommand
	defer func() { splitCommand = split }()
	splitCommand = func(s string) ([]string, error) {
		calls++
		parsed += len(s)
		return split(s)
	}

	var names []string
	for i := 0; i < 1000; i++ {
		names = append(names, fmt.Sprintf("a%d\n\n# it's %d\nb", i, i))
	}
	command := "rm"
	for _, name := range names {
		command += " " + quoteArg(name)
	}

	r := Run{generated: true}
	var pending pendingCommand
	var fields []string
	for _, line := range strings.SplitAfter(command+"\n", "\n") {
		got, err := r.parseLine(&pending, line)
		if err != nil {
			t.Fatal(err)
		}
		fields = append(fields, got...)
	}

	if len(fields) != len(names)+1 || fields[1] != names[0] || fields[1000] != names[999] {
		t.Fatalf("got %d fields", len(fields))
	}
	if calls != 1 || parsed > len(command) {
		t.Errorf("parsed %d times, %d bytes for a command of %d", calls, parsed, len(command))
	}
}

// The tracking of the quotes agrees with the parser about whether a command
// goes on in the next line.
func TestOpenSingleQuoteAgreesWithSplit(t *testing.T) {
	const alphabet = "a'\"\\ \n#\t"

	rng := rand.New(rand.NewSource(1))
	for i := 0; i < 20000; i++ {
		b := make([]byte, rng.Intn(14))
		for j := range b {
			b[j] = alphabet[rng.Intn(len(alphabet))]
		}
		s := string(b)

		_, err := shellquote.Split(s)
		if err != nil && !errors.Is(err, shellquote.UnterminatedSingleQuoteError) {
			continue
		}

		// in one piece and line by line
		whole := openSingleQuote(s, false)
		open := whole
		// only a single quoted argument is carried to the next line.
		if !strings.Contains(s, `"`) && !strings.Contains(s, "\\\n") {
			open = false
			for _, line := range strings.SplitAfter(s, "\n") {
				open = openSingleQuote(line, open)
			}
		}
		if want := err != nil; whole != want || open != want {
			t.Fatalf("%q: open %v, by line %v, want %v", s, whole, open, want)
		}
	}
}
