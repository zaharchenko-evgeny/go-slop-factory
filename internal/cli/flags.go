package cli

import (
	"flag"
	"fmt"
	"os"
	"strings"
)

func (s *stringSliceFlag) String() string { return strings.Join(*s, ",") }

func (s *stringSliceFlag) Set(v string) error {
	*s = append(*s, v)
	return nil
}

// textFile reports whether the value of a text flag names a file, as in @notes.md. A text that begins by
// mentioning somebody, as in "@alice, is it safe?", has a space and is a file only when there is one.
func textFile(v string) (path string, ok bool) {
	path, ok = strings.CutPrefix(v, "@")
	if ok && strings.ContainsAny(path, " \t\n") {
		_, err := os.Stat(path)
		ok = err == nil
	}
	return path, ok
}

func readMaybeFile(v string) (string, error) {
	if path, ok := textFile(v); ok {
		b, err := os.ReadFile(path)
		if err != nil {
			return "", fmt.Errorf("read %s: %w", v, err)
		}
		return string(b), nil
	}
	return v, nil
}

// parseFlagsFlexible allows flags to appear before or after positional arguments (e.g. `run T-1 --dry-run`).
func parseFlagsFlexible(fs *flag.FlagSet, args []string) error {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if strings.HasPrefix(arg, "-") && len(arg) > 1 {
			flags = append(flags, arg)
			if !strings.Contains(arg, "=") {
				name := strings.TrimLeft(arg, "-")
				f := fs.Lookup(name)
				isBool := false
				if f != nil {
					if bf, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && bf.IsBoolFlag() {
						isBool = true
					}
				}
				if f != nil && !isBool && i+1 < len(args) {
					i++
					flags = append(flags, args[i])
				}
			}
		} else {
			pos = append(pos, arg)
		}
	}
	return fs.Parse(append(flags, pos...))
}
