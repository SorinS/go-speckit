package bundlerlib

import "testing"

func TestSatisfies(t *testing.T) {
	cases := []struct {
		inst, cons string
		want       bool
	}{
		{"0.12.3.dev0", ">=0.9.0", true},
		{"0.12.3.dev0", ">=0.12.3", false},
		{"0.12.3.dev0", ">=0.12.3.dev0", true},
		{"1.2.3-rc1", ">=1.2.0", true},
		{"1.2.3", "~=1.2", true},
		{"1.3.0", "~=1.2", true},
		{"2.0.0", "~=1.2", false},
		{"1.2.5", "~=1.2.3", true},
		{"1.3.0", "~=1.2.3", false},
		{"1.4.0", "==1.4.*", true},
		{"1.5.0", "==1.4.*", false},
		{"1.4.0", "!=1.4.*", false},
		{"1.2.3", ">1.2.3", false},
		{"1.2.4", ">1.2.3", true},
		{"1.2.3-rc1", "<1.2.3", false},
		{"1.2.3", "<1.2.3", false},
		{"1.0", "==1.0.0", true},
		{"1.2.3", ">=0.9.0,<2.0.0", true},
		{"2.0.0", ">=0.9.0,<2.0.0", false},
		{"1.2.3", "===1.2.3", true},
		{"1.2.3", "===1.2.3.0", false},
		{"1.0.0", "==1.*", true},
	}
	for _, c := range cases {
		got, err := Satisfies(c.inst, c.cons)
		if err != nil {
			t.Errorf("Satisfies(%q,%q) error: %v", c.inst, c.cons, err)
			continue
		}
		if got != c.want {
			t.Errorf("Satisfies(%q,%q)=%v want %v", c.inst, c.cons, got, c.want)
		}
	}
}

func TestVersionEqual(t *testing.T) {
	a, _ := ParseVersion("1.0")
	b, _ := ParseVersion("1.0.0")
	if compareVersions(a, b) != 0 {
		t.Errorf("1.0 != 1.0.0")
	}
}

func TestParseConstraintErrors(t *testing.T) {
	for _, bad := range []string{"1.2.3", ">=x", "~=1"} {
		if _, err := ParseConstraint(bad); err == nil {
			t.Errorf("ParseConstraint(%q) expected error", bad)
		}
	}
	if _, err := ParseConstraint(">=0.9.0"); err != nil {
		t.Errorf("ParseConstraint(>=0.9.0) unexpected error: %v", err)
	}
}

func TestParseVersionErrors(t *testing.T) {
	for _, bad := range []string{"1.2.x", "nope"} {
		_, err := ParseVersion(bad)
		if err == nil {
			t.Errorf("ParseVersion(%q) expected error", bad)
			continue
		}
		want := "Invalid version '" + bad + "': Invalid version: '" + bad + "'"
		if err.Error() != want {
			t.Errorf("ParseVersion(%q) msg=%q want %q", bad, err.Error(), want)
		}
	}
}

func TestIsSemver(t *testing.T) {
	cases := map[string]bool{
		"1.2.3": true, "1.2": false, "v1.2.3": true, "1.2.3-rc1": true, "1.2.3+b": true,
	}
	for in, want := range cases {
		if IsSemver(in) != want {
			t.Errorf("IsSemver(%q)=%v want %v", in, IsSemver(in), want)
		}
	}
}
