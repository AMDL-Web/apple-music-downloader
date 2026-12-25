package shareext

import "testing"

func TestParsePluginkitOutput(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		out  string
		want State
	}{
		{
			name: "enabled",
			out:  "+    me.lyjw.amdl.share(2.7.3-rc.6)\n",
			want: StateEnabled,
		},
		{
			name: "disabled",
			out:  "-    me.lyjw.amdl.share(2.7.3-rc.6)\n",
			want: StateDisabled,
		},
		{
			name: "undecided leading space",
			out:  "     me.lyjw.amdl.share(2.7.3-rc.6)\n",
			want: StateUndecided,
		},
		{
			name: "no matches",
			out:  "(no matches)\n",
			want: StateUndecided,
		},
		{
			name: "ignores prefix-similar sibling id",
			out:  "+    me.lyjw.amdl.shareprobe(1.0)\n-    me.lyjw.amdl.share(2.7.3-rc.6)\n",
			want: StateDisabled,
		},
		{
			name: "enabled wins over duplicate disabled entry",
			out:  "-    me.lyjw.amdl.share(2.7.2)\n+    me.lyjw.amdl.share(2.7.3-rc.6)\n",
			want: StateEnabled,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := parsePluginkitOutput(tc.out, ExtensionID); got != tc.want {
				t.Fatalf("parsePluginkitOutput(%q) = %v, want %v", tc.out, got, tc.want)
			}
		})
	}
}
