package codegen

import "testing"

// TestSimplifyJumps pins the rewrite of the goto form's jumps and labels.
func TestSimplifyJumps(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "goto to the next statement and a block that only jumps on",
			in: `
		v1 = 1
		if v1 == 2 {
			goto L2
		}
		goto L3
	L1:
		;
		return 5
	L2:
		;
		v1 = 8
		goto L4
	L3:
		;
		goto L4
	L4:
		;
		if v1 == 3 {
			goto L1
		}
		goto L10
	L10:
		;
		goto L11
	L11:
		;
		return v1`,
			want: `{
	v1 = 1
	if v1 == 2 {
		goto L2
	}
	goto L4
L1:
	return 5
L2:
	v1 = 8
L4:
	if v1 == 3 {
		goto L1
	}
	return v1
}`,
		},
		{
			name: "a join that only jumps on stays",
			in: `
		if c == 0 {
			goto L1
		}
		if c == 1 {
			goto L1
		}
		return 0
	L2:
		;
		return 2
	L1:
		;
		goto L2`,
			want: `{
	if c == 0 {
		goto L1
	}
	if c == 1 {
		goto L1
	}
	return 0
L2:
	return 2
L1:
	goto L2
}`,
		},
		{
			name: "a run of exits to one label is not nested",
			in: `
		if c == 0 {
			goto L9
		}
		v = 1
		if c == 1 {
			goto L9
		}
		v = 2
		if c == 2 {
			goto L9
		}
		v = 3
		return v
	L9:
		;
		return 0`,
			want: `{
	if c == 0 {
		goto L9
	}
	v = 1
	if c == 1 {
		goto L9
	}
	v = 2
	if c != 2 {
		v = 3
		return v
	}
L9:
	return 0
}`,
		},
		{
			name: "a named label under an unnamed one keeps its statement live",
			in: `
		if c {
			goto L2
		}
		return 1
	L1:
	L2:
		x++
		goto L3
		return 7
	L3:
		;
		return x`,
			want: `{
	if !c {
		return 1
	}
	x++
	goto L3
	return 7
L3:
	return x
}`,
		},
		{
			name: "inverted conditions",
			in: `
		if a != b {
			goto L1
		}
		goto L2
	L1:
		;
		if f < g {
			goto L3
		}
		return 1
	L3:
		;
		if !(x) {
			goto L2
		}
		return 2
	L2:
		;
		return 3`,
			want: `{
	if a == b {
		goto L2
	}
	if !(f < g) {
		return 1
	}
	if x {
		return 2
	}
L2:
	return 3
}`,
		},
		{
			name: "the statements moved into the arm stay in order",
			in: `
		if c == 0 {
			goto L1
		}
		v1 = 2
		v2 = 3
		goto L2
	L1:
		;
		return 0
	L2:
		;
		return v1 + v2`,
			want: `{
	if c != 0 {
		v1 = 2
		v2 = 3
		goto L2
	}
	return 0
L2:
	return v1 + v2
}`,
		},
		{
			name: "a goto at the end of an arm, a case and a block",
			in: `
		switch c {
		case 1:
			v = 2
			goto L1
		default:
			if c == 0 {
				v = 1
				goto L1
			}
			goto L2
		}
	L1:
		;
		{
			v = 3
			goto L2
		}
	L2:
		;
		for {
			goto L3
		}
	L3:
		;
		return v`,
			want: `{
	switch c {
	case 1:
		v = 2
	default:
		if c == 0 {
			v = 1
			goto L1
		}
		goto L2
	}
L1:
	{
		v = 3
	}
L2:
	for {
		goto L3
	}
L3:
	return v
}`,
		},
		{
			name: "an empty endless loop and a label ending a list",
			in: `
		goto L1
	L1:
		;
		goto L2
	L2:
		;
		goto L1
		v = 1
		for {
			if v == 2 {
				goto L4
			}
			v++
		L4:
		}`,
			want: `{
L1:
	goto L1
	v = 1
	for {
		if v == 2 {
			goto L4
		}
		v++
	L4:
	}
}`,
		},
		{
			name: "function literals have labels of their own, labeled loops keep theirs",
			in: `
		f := func() {
			goto L1
		L1:
			;
			x()
		}
	L1:
		;
	L5:
		for {
			if c == 0 {
				break L5
			}
			goto L1
		}
		f()`,
			want: `{
	f := func() {
		x()
	}
L5:
	for {
		if c == 0 {
			break L5
		}
		goto L5
	}
	f()
}`,
		},
		{
			name: "a jump after another one goes, also at the end of a list",
			in: `
	L0:
		for {
			for {
				if a > 3 {
					continue
				}
				break
				break
			}
			if a > 4 {
				a++
				continue
				break L0
			}
		}
		return a`,
			want: `{
	for {
		for {
			if a > 3 {
				continue
			}
			break
		}
		if a > 4 {
			a++
			continue
		}
	}
	return a
}`,
		},
		{
			name: "the last statement of a dead run stays",
			in: `
	L0:
		;
		if a > 3 {
			return a
		}
		goto L0
		a++
		goto L0`,
			want: `{
L0:
	if a > 3 {
		return a
	}
	goto L0
	a++
	goto L0
}`,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := rewrittenBody(t, unindent(tc.in), simplifyJumps)
			if got != tc.want {
				t.Errorf("got:\n%s\nwant:\n%s", got, tc.want)
			}
		})
	}
}
