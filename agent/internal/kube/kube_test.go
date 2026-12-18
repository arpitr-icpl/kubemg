package kube

import (
	"bytes"
	"io"
	"strconv"
	"strings"
	"testing"
)

func TestURLJoinsPathsWithoutDoubleSlashes(t *testing.T) {
	client, err := New(Options{APIURL: "https://kubernetes.default.svc/", InsecureSkipVerify: true})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}

	cases := map[string]string{
		"/api/v1/pods":                 "https://kubernetes.default.svc/api/v1/pods",
		"api/v1/pods":                  "https://kubernetes.default.svc/api/v1/pods",
		"/api/v1/pods?labelSelector=a": "https://kubernetes.default.svc/api/v1/pods?labelSelector=a",
		"/apis/apps/v1/deployments":    "https://kubernetes.default.svc/apis/apps/v1/deployments",
	}

	for in, want := range cases {
		if got := client.URL(in); got != want {
			t.Errorf("URL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNewRejectsAnUnreadableCA(t *testing.T) {
	if _, err := New(Options{CAPath: "/nonexistent/ca.crt"}); err == nil {
		t.Fatal("expected a missing cluster CA to be fatal rather than silently insecure")
	}
}

func TestReadBodyEnforcesTheCap(t *testing.T) {
	small := io.NopCloser(strings.NewReader("hello"))
	got, err := ReadBody(small)
	if err != nil {
		t.Fatalf("ReadBody: %v", err)
	}
	if string(got) != "hello" {
		t.Fatalf("ReadBody = %q", got)
	}

	// A response larger than the cap must fail loudly rather than push the pod
	// past its memory limit.
	oversized := io.NopCloser(bytes.NewReader(make([]byte, MaxResponseBody+1)))
	if _, err := ReadBody(oversized); err == nil {
		t.Fatal("expected an oversized response to be refused")
	}
}

func TestParseResponseLimit(t *testing.T) {
	for raw, want := range map[string]int{
		"":                    MaxResponseLimit,
		"  ":                  MaxResponseLimit,
		"33554432":            32 << 20,
		" 67108864 ":          64 << 20,
		strconv.Itoa(8 << 20): 8 << 20,
	} {
		got, err := ParseResponseLimit(raw)
		if err != nil || got != want {
			t.Errorf("ParseResponseLimit(%q) = %d, %v; want %d", raw, got, err, want)
		}
	}

	// Anything else is refused, not rounded or defaulted: a typo must not look
	// like a setting that does nothing.
	for _, raw := range []string{"32MiB", "32m", "-1", "0", "1048576", "8388607", "67108865", "1.5", "abc"} {
		if _, err := ParseResponseLimit(raw); err == nil {
			t.Errorf("ParseResponseLimit(%q) was accepted", raw)
		}
	}
}

// The server recognises the refusal by this exact text (bastion
// agentResponseTooLarge, and every server already deployed), which is what lets
// a console list ask again for a smaller page. A server pins the same string, in
// its own module, so a change on either side fails a test on that side.
func TestTheSizeRefusalIsTheTextOnTheWire(t *testing.T) {
	const onTheWire = "response from the API server is too large to tunnel"
	if got := ErrResponseTooLarge.Error(); got != onTheWire {
		t.Fatalf("ErrResponseTooLarge = %q, want exactly %q", got, onTheWire)
	}
}

func TestNewRefusesACapOutsideTheRange(t *testing.T) {
	for _, limit := range []int{1, MinResponseLimit - 1, MaxResponseLimit + 1} {
		if _, err := New(Options{InsecureSkipVerify: true, MaxResponseBody: limit}); err == nil {
			t.Errorf("a cap of %d was accepted", limit)
		}
	}
}

// The ceiling the server announces and the agent's own cap meet at the lower of
// the two; a server that announced none leaves the default.
func TestEffectiveLimitIsTheLowerOfTheTwo(t *testing.T) {
	for _, tc := range []struct{ own, announced, want int }{
		{MaxResponseLimit, 0, MaxResponseBody},
		{MaxResponseLimit, 32 << 20, 32 << 20},
		{16 << 20, 32 << 20, 16 << 20},
		{MaxResponseLimit, 16 << 20, 16 << 20},
		{MaxResponseBody, 32 << 20, MaxResponseBody},
	} {
		if got := EffectiveLimit(tc.own, tc.announced); got != tc.want {
			t.Errorf("EffectiveLimit(%d, %d) = %d, want %d", tc.own, tc.announced, got, tc.want)
		}
	}
}
