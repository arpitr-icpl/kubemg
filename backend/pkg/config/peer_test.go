package config

import "testing"

func TestPeerAddrsAreCheckedTogether(t *testing.T) {
	for _, tc := range []struct{ listen, advertise, want string }{
		{":8445", "192.0.2.7:9000", "192.0.2.7:9000"},
		{":8445", "[2001:db8::7]:9000", "[2001:db8::7]:9000"},
		// A pod's own address, as the downward API gives it.
		{":8445", "192.0.2.7", "192.0.2.7:8445"},
		{":8445", "2001:db8::7", "[2001:db8::7]:8445"},
		{":8445", "kubemg-0.peers", "kubemg-0.peers:8445"},
		{":8445", "", ""},
		{":8445", ":8445", ""},
		{":8445", "a:b:c", ""},
		{":8445", "0.0.0.0:8445", ""},
		{":0", "192.0.2.7", ""},
		{"", "192.0.2.7:8445", ""},
	} {
		got, err := PeerAddr(tc.listen, tc.advertise)
		if got != tc.want || (err == nil) != (tc.want != "") {
			t.Errorf("PeerAddr(%q, %q) = %q, %v; want %q", tc.listen, tc.advertise, got, err, tc.want)
		}
	}
	if got, err := PeerAddr("", ""); got != "" || err != nil {
		t.Errorf("alone = %q, %v", got, err)
	}
}
