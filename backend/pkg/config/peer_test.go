package config

import "testing"

func TestPeerAddrsAreCheckedTogether(t *testing.T) {
	for _, tc := range []struct {
		listen, advertise string
		ok                bool
	}{
		{"", "", true},
		{":8445", "192.0.2.7:8445", true},
		{":8445", "[2001:db8::7]:8445", true},
		{":8445", "", false},
		{":8445", ":8445", false},
		{":8445", "0.0.0.0:8445", false},
		{":8445", "192.0.2.7", false},
		{"", "192.0.2.7:8445", false},
	} {
		if err := ParsePeerAddrs(tc.listen, tc.advertise); (err == nil) != tc.ok {
			t.Errorf("ParsePeerAddrs(%q, %q) = %v", tc.listen, tc.advertise, err)
		}
	}
}
