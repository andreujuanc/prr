The input is a unified diff. Every hunk line is prefixed with its line
number in the new (head) version of the file followed by `: `, like
` 42: +code` (the number is left-padded with spaces so the column of
`:` lines up); removed (`-`) lines have no number. When you emit `line`
and `end_line` for AOIs, copy the exact number you see at the start of
the line — do not compute or count from the `@@` hunk headers. The
prefix and the `+`/`-`/space diff marker are not part of the code.
