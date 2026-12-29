package shellprog

import (
	"slices"
	"strings"
	"testing"
)

func TestProgram(t *testing.T) {
	for _, c := range []struct{ command, want string }{
		{"make", "make"},
		{"git push", "git"},
		{" \t\n  make check", "make"},
		{"make;ls", "make"}, {"make&", "make"}, {"make|tee log", "make"}, {"make&&ls", "make"}, {"make\nls", "make"},
		{"python3 -m x", "python"}, {"pip3 install y", "pip"},
		{"ynh run", "ynh"}, {"ynm recall", "ynm"}, {"ynf", "ynf"}, {"ynr query session x", "ynr"}, {"termq list", "termq"}, {"bd ready", "bd"},

		// Comment lines.
		{"# build\nmake", "make"}, {"# a\n  # b\n\nmake", "make"}, {"# only", ""},

		// Assignments, as a prefix or as a step.
		{"FOO=x make", "make"}, {"A=1 B= C=$HOME D=${HOME}/x make", "make"}, {`A='a b' B="c $D e" make`, "make"},
		{"FOO=x && make", "make"}, {"FOO=x&&make", "make"}, {"FOO=x; make", "make"}, {"FOO=x\nmake", "make"},
		{"FOO=a./~:@%+,=-_9 make", "make"},
		{"FOO=x", ""}, {"FOO=x;", ""},
		{"FOO=$(cat k) make", ""}, {"FOO=`cat k` make", ""}, {`FOO=a\ b make`, ""}, {"FOO=* make", ""}, {"FOO={a,b} make", ""},
		{"FOO=>x make", ""}, {"FOO=x>y make", ""}, {"FOO=(a b) make", ""}, {`FOO="a$(x)" make`, ""}, {`FOO="a\"" make`, ""},
		{"FOO=\"`x`\" make", ""}, {"FOO='open make", ""}, {`FOO="open make`, ""}, {"FOO=$1 make", ""}, {"FOO=$'a' make", ""},
		{"FOO=${A:-b} make", ""}, {"FOO=a#b make", ""}, {"FOO=é make", ""}, {"FOO+=x make", ""}, {"9A=x make", ""},
		{"FOO=x || make", ""}, {"FOO=x | make", ""}, {"FOO=x & make", ""}, {"FOO=x;; make", ""},

		// cd steps.
		{"cd x && make", "make"}, {"cd x;make", "make"}, {"cd x\nmake", "make"}, {"cd && make", "make"}, {"cd&&make", "make"},
		{`cd "$HOME/a b" && make`, "make"}, {"cd ~/x && cd y && FOO=1 make", "make"}, {"cd x &&\n# then\nmake", "make"},
		{"cd x", "cd"}, {"cd", "cd"}, {"cd x;", "cd"}, {"cd x\n", "cd"}, {"cd x \n\n ", "cd"},
		{"cd x &&", ""},
		{"cd x || make", ""}, {"cd x | make", ""}, {"cd x & make", ""}, {"cd a b && make", ""}, {"cd -- x && make", ""},
		{"cd $(pwd) && make", ""}, {"cd x >log && make", ""}, {`cd a\ b && make`, ""}, {"cd x;; make", ""},
		{"cd () { :; }", ""}, {"cd x && unlisted", ""}, {"cd x && ./make", ""}, {"cd x\r\nmake", ""},

		// No value.
		{"", ""}, {"   ", ""}, {"unlisted", ""}, {"Make", ""}, {"env make", ""}, {"sudo make", ""}, {"time make", ""},
		{`"make"`, ""}, {"'make'", ""}, {"./x/git", ""}, {"/usr/bin/git", ""}, {"make/x", ""}, {`ma\ke`, ""}, {"ma$x", ""},
		{"make>log", ""}, {"make\r", ""}, {"make\x00", ""}, {"makeé", ""},
		{"make()", ""}, {"make () { :; }", ""},
		{"(make)", ""}, {"{ make; }", ""}, {"if true; then make; fi", ""}, {"for x in a; do make; done", ""}, {"! make", ""},
	} {
		if got := Program(c.command); got != c.want {
			t.Errorf("Program(%q) = %q, want %q", c.command, got, c.want)
		}
	}
}

// TestProgramCut: where a line longer than maxRead is cut, the cut ends no word, argument, comment
// or command.
func TestProgramCut(t *testing.T) {
	// at pads head with filler so that tail starts at byte maxRead: everything from tail is cut off.
	at := func(before, filler, head, tail string) string {
		n := maxRead - len(before) - len(head)
		return before + strings.Repeat(filler, n) + head + tail
	}
	for name, c := range map[string]struct{ command, want string }{
		"program word":             {at("", " ", "make", "x"), ""},
		"program word, then space": {at("", " ", "make", " x"), ""},
		"separator read":           {at("", " ", "make ", "x"), ""},
		"word ended inside":        {at("", " ", "make x", "y"), "make"},
		"blanks up to the cut":     {at("make", " ", "", "()"), ""},
		"lone cd":                  {at("", " ", "cd", " x && make"), ""},
		"cd argument":              {at("cd ", "a", "", "a && make"), ""},
		"cd, argument ends":        {at("cd ", "a", "", " && make"), ""},
		"cd, then blank":           {at("cd ", "a", " ", "&& make"), ""},
		"cd, half a separator":     {at("cd ", "a", " &", "& make"), ""},
		"cd, separator":            {at("cd ", "a", ";", "make"), ""},
		"cd, newline":              {at("cd ", "a", "\n", "make"), ""},
		"assignment value":         {at("A=", "a", "", " make"), ""},
		"single quote":             {at("A='", "a", "", "' make"), ""},
		"double quote":             {at(`A="`, "a", "", `" make`), ""},
		"parameter":                {at("A=", "a", "$B", "C make"), ""},
		"comment":                  {at("#", "a", "", "\nmake"), ""},
		"exactly maxRead":          {at("", " ", "make", ""), "make"},
		"lone cd of maxRead":       {at("cd ", "a", "", ""), "cd"},
	} {
		if got := Program(c.command); got != c.want {
			t.Errorf("%s: Program(...%q) = %q, want %q", name, c.command[maxRead-8:], got, c.want)
		}
	}
}

func TestNamesAreSQLSafe(t *testing.T) {
	if !slices.IsSorted(Names) {
		t.Error("Names is not sorted")
	}
	for _, n := range Names {
		if strings.Trim(n, "abcdefghijklmnopqrstuvwxyz0123456789") != "" {
			t.Errorf("%q is not only a-z and 0-9", n)
		}
	}
}

func FuzzProgram(f *testing.F) {
	for _, s := range []string{"make", "cd x && make", "A=$B; # c\npython3 x", `cd "a" && FOO='b' git`, "cd x", strings.Repeat("a", maxRead+1)} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if got := Program(s); got != "" && !Known(got) {
			t.Errorf("Program(%q) = %q, which is not on the list", s, got)
		}
	})
}
