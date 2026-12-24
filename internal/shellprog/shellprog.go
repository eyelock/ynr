// Package shellprog holds the shell program names ynr keeps, shared by the relay, which drops any
// other value of the Attribute, and the queries, which show no other.
package shellprog

// Attribute is where Claude Code names the first program of a shell call.
const Attribute = "bash_argv0"

// Names is the list, ynr's own: it does not rely on the vendor's. Each name is only a-z and 0-9,
// so it can be written into SQL as it stands.
var Names = []string{
	"awk", "base64", "bash", "brew", "bun", "cargo", "cat", "cd", "chmod", "chown", "cmake",
	"cp", "curl", "cut", "date", "deno", "df", "diff", "dig", "dirname", "docker", "du",
	"echo", "env", "false", "find", "gh", "git", "go", "gradle", "grep", "head", "helm",
	"java", "jq", "kill", "kubectl", "ln", "ls", "make", "mkdir", "mv", "mvn", "node", "npm",
	"npx", "perl", "pgrep", "pip", "pkill", "pnpm", "printf", "ps", "pwd", "pytest", "python",
	"rg", "rm", "rsync", "ruby", "rustc", "scp", "sed", "seq", "sh", "sleep", "sort", "ssh",
	"swift", "tail", "tar", "tee", "terraform", "test", "touch", "tr", "true", "uname",
	"uniq", "uv", "wc", "wget", "which", "xargs", "yarn", "zsh",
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
