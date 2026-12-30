package command

import (
	"flag"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/kballard/go-shellquote"
	"github.com/urfave/cli/v2"

	"github.com/peak/s5cmd/v2/storage/url"
)

func commandFromContext(c *cli.Context) string {
	cmd := c.Command.FullName()

	for _, f := range c.Command.Flags {
		flagname := f.Names()[0]
		for _, flagvalue := range contextValue(c, flagname) {
			cmd = fmt.Sprintf("%s --%s=%v", cmd, flagname, flagvalue)
		}
	}

	if c.Args().Len() > 0 {
		cmd = fmt.Sprintf("%v %v", cmd, strings.Join(c.Args().Slice(), " "))
	}

	return cmd
}

// contextValue traverses context and its ancestor contexts to find
// the flag value and returns string slice.
func contextValue(c *cli.Context, flagname string) []string {
	for _, c := range c.Lineage() {
		if !c.IsSet(flagname) {
			continue
		}

		val := c.Value(flagname)
		switch val.(type) {
		case cli.StringSlice:
			return c.StringSlice(flagname)
		case cli.Int64Slice, cli.IntSlice:
			values := c.Int64Slice(flagname)
			var result []string
			for _, v := range values {
				result = append(result, strconv.FormatInt(v, 10))
			}
			return result
		case string:
			return []string{c.String(flagname)}
		case bool:
			return []string{strconv.FormatBool(c.Bool(flagname))}
		case int, int64:
			return []string{strconv.FormatInt(c.Int64(flagname), 10)}
		default:
			return []string{fmt.Sprintf("%v", val)}
		}
	}

	return nil
}

// quoteArg quotes s so that the run command reads it back unchanged. It keeps
// the double quoted form where that works. Where it does not, such as for a
// tab, a narrow no-break space or a byte that is not valid UTF-8, it uses
// single quotes, in which every byte stands for itself.
func quoteArg(s string) string {
	quoted := fmt.Sprintf("%q", s)
	if words, err := shellquote.Split(quoted); err == nil && len(words) == 1 && words[0] == s {
		return quoted
	}
	return "'" + escapeSingleQuoted(s) + "'"
}

// escapeSingleQuoted prepares s to be put between single quotes. A single
// quote cannot appear there, so it closes them, adds an escaped quote and
// opens them again.
func escapeSingleQuoted(s string) string {
	return strings.ReplaceAll(s, "'", `'\''`)
}

// generateCommand generates command string from given context, app command, default flags and urls.
// A default flag with a nil value is omitted from the generated command, even
// if it is set in the given context.
func generateCommand(c *cli.Context, cmd string, defaultFlags map[string]interface{}, urls ...*url.URL) (string, error) {
	command := AppCommand(cmd)
	flagset := flag.NewFlagSet(command.Name, flag.ContinueOnError)

	var args []string
	dashed := false
	for _, url := range urls {
		dashed = dashed || strings.HasPrefix(url.String(), "-")
		args = append(args, quoteArg(url.String()))
	}
	// a local name such as "-file" must not be read as a flag.
	if dashed {
		args = append([]string{"--"}, args...)
	}

	flags := []string{}
	for flagname, flagvalue := range defaultFlags {
		if flagvalue == nil {
			continue
		}
		flags = append(flags, fmt.Sprintf("--%s='%s'", flagname, escapeSingleQuoted(fmt.Sprint(flagvalue))))
	}

	isDefaultFlag := func(flagname string) bool {
		_, ok := defaultFlags[flagname]
		return ok
	}

	for _, f := range command.Flags {
		flagname := f.Names()[0]
		if isDefaultFlag(flagname) || !c.IsSet(flagname) {
			continue
		}

		for _, flagvalue := range contextValue(c, flagname) {
			flags = append(flags, fmt.Sprintf("--%s='%s'", flagname, escapeSingleQuoted(flagvalue)))
		}
	}

	sort.Strings(flags)
	flags = append(flags, args...)
	flags = append([]string{command.Name}, flags...)

	err := flagset.Parse(flags)
	if err != nil {
		return "", err
	}

	cmdCtx := cli.NewContext(c.App, flagset, c)
	return strings.TrimSpace(commandFromContext(cmdCtx)), nil
}
