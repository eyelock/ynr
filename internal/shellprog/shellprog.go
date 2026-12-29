// Package shellprog holds the shell program names ynr keeps, shared by the relay, which drops any
// other value of the Attribute and derives a name from a command line (Program), and the queries,
// which show no other.
package shellprog

import "strings"

// Attribute is where Claude Code names the first program of a shell call.
const Attribute = "bash_argv0"

// Names is the list, ynr's own: it does not rely on the vendor's. Each name is only a-z and 0-9,
// so it can be written into SQL as it stands.
var Names = []string{
	"awk", "base64", "bash", "bd", "brew", "bun", "cargo", "cat", "cd", "chmod", "chown", "cmake",
	"cp", "curl", "cut", "date", "deno", "df", "diff", "dig", "dirname", "docker", "du",
	"echo", "env", "false", "find", "gh", "git", "go", "gradle", "grep", "head", "helm",
	"java", "jq", "kill", "kubectl", "ln", "ls", "make", "mkdir", "mv", "mvn", "node", "npm",
	"npx", "perl", "pgrep", "pip", "pkill", "pnpm", "printf", "ps", "pwd", "pytest", "python",
	"rg", "rm", "rsync", "ruby", "rustc", "scp", "sed", "seq", "sh", "sleep", "sort", "ssh",
	"swift", "tail", "tar", "tee", "termq", "terraform", "test", "touch", "tr", "true", "uname",
	"uniq", "uv", "wc", "wget", "which", "xargs", "yarn", "ynf", "ynh", "ynm", "ynr", "zsh",
}

var known = func() map[string]bool {
	m := make(map[string]bool, len(Names))
	for _, n := range Names {
		m[n] = true
	}
	return m
}()

// Known reports whether v is, whole and in this case, a name on the list.
func Known(v string) bool { return known[v] }

// maxRead is how many bytes of a command line Program reads.
const maxRead = 4096

// aliases are the names Claude Code reads as another.
var aliases = map[string]string{"python3": "python", "pip3": "pip"}

// Program returns the name of the program a shell command line names, when it is a word on the
// list, and "" otherwise, so a result is never text of the command's own. It passes over comment
// lines, NAME=value steps and prefixes, and cd steps ended by &&, ; or a newline; cd is the answer
// only when nothing follows it. It is not a shell parser: whatever it cannot read with certainty (a
// substitution, a redirect, a quoted program, a path, a wrapper, a compound command) gives "".
//
// It reads at most the first maxRead bytes, once. Where it cuts a longer line it puts a byte that
// ends nothing, so the cut is never taken as the end of a word, argument, comment or command.
func Program(command string) string {
	s := command
	if len(s) > maxRead {
		s = s[:maxRead] + "\x00"
	}
	for {
		s = strings.TrimLeft(s, " \t\n")
		if strings.HasPrefix(s, "#") {
			end := strings.IndexByte(s, '\n')
			if end < 0 {
				return ""
			}
			s = s[end:]
			continue
		}
		n := 0
		for n < len(s) && (nameByte(s[n]) || s[n] == '.' || s[n] == '+' || s[n] == '-') {
			n++
		}
		word, rest := s[:n], s[n:]
		switch {
		case strings.HasPrefix(rest, "=") && isName(word):
			var ok bool
			if s, ok = skipAssignment(rest[1:]); !ok {
				return ""
			}
		case word == "" || rest != "" && !strings.ContainsRune(" \t\n;&|", rune(rest[0])):
			return ""
		case word == "cd":
			after, sep, ok := skipCd(rest)
			switch {
			case !ok:
				return ""
			case strings.TrimLeft(after, " \t\n") != "":
				s = after
			case sep == "&&": // the line stops short
				return ""
			default:
				return "cd"
			}
		default:
			if a, ok := aliases[word]; ok {
				word = a
			}
			// env is on the list, but as a wrapper it does not name the program. A ( after the word
			// defines a function; a 0 byte there means the cut hides what follows.
			r := strings.TrimLeft(rest, " \t")
			if word == "env" || !Known(word) || r != "" && (r[0] == '(' || r[0] == 0) {
				return ""
			}
			return word
		}
	}
}

// skipAssignment passes over the value of NAME=value, and the end of the step if one follows.
func skipAssignment(s string) (rest string, ok bool) {
	n := argument(s)
	if n < 0 {
		return "", false
	}
	s = strings.TrimLeft(s[n:], " \t")
	s = s[len(separator(s)):]
	if strings.HasPrefix(s, "&") || strings.HasPrefix(s, ";") {
		return "", false
	}
	return s, true
}

// skipCd passes over the argument of a cd, if it has one, and the separator that ends the step.
// ok is false unless the step ends there: at a separator or at the end of the text.
func skipCd(s string) (rest, sep string, ok bool) {
	s = strings.TrimLeft(s, " \t")
	n := argument(s)
	if n < 0 {
		return "", "", false
	}
	s = strings.TrimLeft(s[n:], " \t")
	sep = separator(s)
	return s[len(sep):], sep, s == "" || sep != ""
}

// separator is the end of a step Program may pass over at the start of s, or "".
func separator(s string) string {
	switch {
	case strings.HasPrefix(s, "&&"):
		return "&&"
	case strings.HasPrefix(s, ";") && !strings.HasPrefix(s, ";;"):
		return ";"
	case strings.HasPrefix(s, "\n"):
		return "\n"
	}
	return ""
}

// argument is the length of the argument or value at the start of s, made of plain characters,
// '...', "..." with no backslash or backtick, $NAME and ${NAME}. It is -1 for anything else.
func argument(s string) int {
	i := 0
	for i < len(s) {
		c := s[i]
		switch {
		case nameByte(c) || strings.IndexByte("./~:@%+,=-", c) >= 0:
			i++
		case c == '$':
			n := parameter(s[i:])
			if n == 0 {
				return -1
			}
			i += n
		case c == '\'':
			end := strings.IndexByte(s[i+1:], '\'')
			if end < 0 {
				return -1
			}
			i += end + 2
		case c == '"':
			n := quoted(s[i:])
			if n == 0 {
				return -1
			}
			i += n
		case strings.IndexByte(" \t\n;&", c) >= 0:
			return i
		default:
			return -1
		}
	}
	return i
}

// quoted is the length of the double-quoted text at the start of s, or 0.
func quoted(s string) int {
	for i := 1; i < len(s); {
		switch s[i] {
		case '"':
			return i + 1
		case '\\', '`':
			return 0
		case '$':
			n := parameter(s[i:])
			if n == 0 {
				return 0
			}
			i += n
		default:
			i++
		}
	}
	return 0
}

// parameter is the length of $NAME or ${NAME} at the start of s, or 0.
func parameter(s string) int {
	start := 1
	braced := strings.HasPrefix(s, "${")
	if braced {
		start = 2
	}
	end := start
	for end < len(s) && nameByte(s[end]) {
		end++
	}
	if !isName(s[start:end]) {
		return 0
	}
	if braced {
		if end == len(s) || s[end] != '}' {
			return 0
		}
		end++
	}
	return end
}

// nameByte reports whether c is an ASCII letter, digit or underscore.
func nameByte(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// isName reports whether s is a shell variable name.
func isName(s string) bool {
	if s == "" || s[0] >= '0' && s[0] <= '9' {
		return false
	}
	for i := range len(s) {
		if !nameByte(s[i]) {
			return false
		}
	}
	return true
}
