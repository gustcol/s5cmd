package command

import (
	"flag"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/urfave/cli/v2"

	"github.com/peak/s5cmd/v2/storage/url"
)

// pieces that are likely to upset quoting or the line reader.
var namePieces = []string{
	"a", "Z", "0", "/", " ", "\t", "\n", "\r", "'", `"`, `\`, "$", "`", "-", "--",
	"#", "*", "?", "[", "]", "{", "}", "(", ")", ";", "&", "|", "<", ">", "!", "~",
	"=", ",", "%", `\n`, `\t`, `\u0041`, "\u00a0", "\u202f", "\u2028", "\ufeff",
	"\U0001F600", "\x00", "\x01", "\x7f", "\xe9", "\xff",
}

func randomName(r *rand.Rand) string {
	var b strings.Builder
	for i := r.IntN(12) + 1; i > 0; i-- {
		b.WriteString(namePieces[r.IntN(len(namePieces))])
	}
	return b.String()
}

// Every generated command, fed to the line reader of run, gives back exactly
// the names that went into it.
func TestGenerateCommandRoundTripsNames(t *testing.T) {
	c := cli.NewContext(cli.NewApp(), flag.NewFlagSet("sync", flag.ContinueOnError), nil)
	c.Command = NewSyncCommand()

	r := rand.New(rand.NewPCG(1, 2))
	run := Run{generated: true}

	for i := 0; i < 5000; i++ {
		var urls []*url.URL
		var want []string
		for n := r.IntN(3) + 1; n > 0; n-- {
			name := randomName(r)
			u, err := url.New(name, url.WithRaw(true))
			if err != nil {
				t.Fatalf("%q: %v", name, err)
			}
			urls = append(urls, u)
			want = append(want, u.String())
		}

		command, err := generateCommand(c, "cp", map[string]interface{}{"raw": true}, urls...)
		if err != nil {
			t.Fatalf("%q: %v", want, err)
		}

		var pending pendingCommand
		var fields []string
		lines := strings.SplitAfter(command+"\n", "\n")
		for j, line := range lines {
			got, err := run.parseLine(&pending, line)
			if err != nil {
				t.Fatalf("%q: line %d of %q: %v", want, j, command, err)
			}
			if got != nil {
				if fields != nil {
					t.Fatalf("%q: read as two commands: %q", want, command)
				}
				fields = got
			}
		}
		if len(fields) < len(want)+2 || pending.open {
			t.Fatalf("%q: fields %q from %q", want, fields, command)
		}

		args := fields[len(fields)-len(want):]
		for j := range want {
			if args[j] != want[j] {
				t.Fatalf("%q: read back as %q from %q", want, args, command)
			}
		}

		// a name that starts with a dash is kept apart from the flags
		terminated := fields[len(fields)-len(want)-1] == "--"
		dashed := false
		for _, name := range want {
			dashed = dashed || strings.HasPrefix(name, "-")
		}
		if terminated != dashed {
			t.Fatalf("%q: -- present %v, in %q", want, terminated, fields)
		}
	}
}

// A person's run file is read line by line, as it always was.
func TestRunParseLineOfRunFile(t *testing.T) {
	testcases := []struct {
		line    string
		want    []string
		wantErr bool
	}{
		{line: "cp a b\n", want: []string{"cp", "a", "b"}},
		{line: "  cp\ta\t b  \r\n", want: []string{"cp", "a", "b"}},
		{line: `cp "a b" 'c d'`, want: []string{"cp", "a b", "c d"}},
		{line: `cp a\ b c\\d`, want: []string{"cp", "a b", `c\d`}},
		{line: `cp "a\"b" "c\$d" "e\tf"`, want: []string{"cp", `a"b`, "c$d", `e\tf`}},
		{line: `cp 'a\n' 'it'\''s'`, want: []string{"cp", `a\n`, "it's"}},
		{line: `cp pre"mid"'post' x`, want: []string{"cp", "premidpost", "x"}},
		{line: `cp --exclude='*.txt' "s3://b/#x" y # z`, want: []string{"cp", "--exclude=*.txt", "s3://b/#x", "y", "#", "z"}},
		{line: "cp \"\" x", want: []string{"cp", "", "x"}},
		{line: "   \n"},
		{line: "# cp 'a\n"},
		{line: "cp 'a\n", wantErr: true},
		{line: "cp \"a\n", wantErr: true},
		{line: "cp a\\", wantErr: true},
	}

	for _, tc := range testcases {
		var pending pendingCommand
		got, err := Run{}.parseLine(&pending, tc.line)
		if (err != nil) != tc.wantErr {
			t.Errorf("%q: error %v", tc.line, err)
			continue
		}
		if !tc.wantErr && strings.Join(got, "|") != strings.Join(tc.want, "|") || len(got) != len(tc.want) && !tc.wantErr {
			t.Errorf("%q: got %q, want %q", tc.line, got, tc.want)
		}
		if pending.open {
			t.Errorf("%q: kept %q for the next line", tc.line, pending.text.String())
		}
	}
}
