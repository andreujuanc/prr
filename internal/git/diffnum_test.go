package git

import "testing"

// Review prompts show diffs through NumberDiffLines so the model copies
// a line number instead of counting from the "@@" header. The numbers
// must be the head-side line numbers GitHub anchors RIGHT comments on.
func TestNumberDiffLines(t *testing.T) {
	tests := []struct {
		name, in, want string
	}{
		{
			name: "context, removed, added",
			in: "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n" +
				"@@ -8,4 +8,5 @@ func f() {\n" +
				" \tx := 1\n" +
				"-\ty := 2\n" +
				"+\ty := 3\n" +
				"+\tz := 4\n" +
				" \n" +
				" \treturn\n",
			want: "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n" +
				"@@ -8,4 +8,5 @@ func f() {\n" +
				" 8:  \tx := 1\n" +
				"    -\ty := 2\n" +
				" 9: +\ty := 3\n" +
				"10: +\tz := 4\n" +
				"11:  \n" +
				"12:  \treturn\n",
		},
		{
			// An added line whose text starts with "++" or "@@ " is
			// still a body line: the hunk counts decide, not the prefix.
			name: "header-looking body lines",
			in:   "@@ -1,0 +1,2 @@\n+++ not a header\n+@@ -1 +1 @@ nor this\n",
			want: "@@ -1,0 +1,2 @@\n1: +++ not a header\n2: +@@ -1 +1 @@ nor this\n",
		},
		{
			name: "two hunks, no newline marker, no trailing newline",
			in:   "@@ -1 +1 @@\n-a\n+b\n\\ No newline at end of file\n@@ -20,2 +20,2 @@\n c\n-d\n+e",
			want: "@@ -1 +1 @@\n    -a\n 1: +b\n    \\ No newline at end of file\n@@ -20,2 +20,2 @@\n20:  c\n    -d\n21: +e",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := NumberDiffLines(tc.in)
			if got != tc.want {
				t.Errorf("got:\n%s\nwant:\n%s", got, tc.want)
			}
		})
	}
}

func TestParseDiffLinesHunks(t *testing.T) {
	lines := ParseDiffLines("@@ -1,2 +1,2 @@\n a\n+b\n@@ -10,1 +10,1 @@\n+c\n")
	var hunks []int
	for _, l := range lines {
		if l.New > 0 {
			hunks = append(hunks, l.Hunk)
		}
	}
	if len(hunks) != 3 || hunks[0] != 1 || hunks[1] != 1 || hunks[2] != 2 {
		t.Errorf("hunk indexes = %v, want [1 1 2]", hunks)
	}
}
