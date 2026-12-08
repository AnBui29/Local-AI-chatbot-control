package proxy

import "testing"

func TestNormalizeCommonFormats(t *testing.T) {
	cases := []struct {
		name string
		in   Input
		want Proxy
	}{
		{
			name: "full url",
			in:   Input{Raw: "http://alice:secret@1.2.3.4:8080"},
			want: Proxy{Scheme: "http", Host: "1.2.3.4", Port: 8080, Username: "alice", Password: "secret"},
		},
		{
			name: "host port user pass",
			in:   Input{Raw: "1.2.3.4:8080:alice:secret"},
			want: Proxy{Scheme: "http", Host: "1.2.3.4", Port: 8080, Username: "alice", Password: "secret"},
		},
		{
			name: "user pass host port",
			in:   Input{Raw: "alice:secret:1.2.3.4:8080"},
			want: Proxy{Scheme: "http", Host: "1.2.3.4", Port: 8080, Username: "alice", Password: "secret"},
		},
		{
			name: "credentials at host",
			in:   Input{Raw: "alice:secret@1.2.3.4:8080"},
			want: Proxy{Scheme: "http", Host: "1.2.3.4", Port: 8080, Username: "alice", Password: "secret"},
		},
		{
			name: "host contains port",
			in:   Input{Host: "1.2.3.4:8080", Username: "alice", Password: "secret"},
			want: Proxy{Scheme: "http", Host: "1.2.3.4", Port: 8080, Username: "alice", Password: "secret"},
		},
		{
			name: "host and port fields swapped",
			in:   Input{Host: "8080", Port: "1.2.3.4", Username: "alice", Password: "secret"},
			want: Proxy{Scheme: "http", Host: "1.2.3.4", Port: 8080, Username: "alice", Password: "secret"},
		},
		{
			name: "ipv6 url",
			in:   Input{Raw: "http://alice:secret@[2001:4860:4860::8888]:8080"},
			want: Proxy{Scheme: "http", Host: "2001:4860:4860::8888", Port: 8080, Username: "alice", Password: "secret"},
		},
		{
			name: "ipv6 bracket host",
			in:   Input{Host: "[2001:4860:4860::8888]:8080", Username: "alice", Password: "secret"},
			want: Proxy{Scheme: "http", Host: "2001:4860:4860::8888", Port: 8080, Username: "alice", Password: "secret"},
		},
		{
			name: "ipv6 bracket line",
			in:   Input{Raw: "[2001:4860:4860::8888]:8080:alice:secret"},
			want: Proxy{Scheme: "http", Host: "2001:4860:4860::8888", Port: 8080, Username: "alice", Password: "secret"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Normalize(tc.in)
			if err != nil {
				t.Fatalf("Normalize: %v", err)
			}
			if got != tc.want {
				t.Fatalf("Normalize = %#v, want %#v", got, tc.want)
			}
		})
	}
}

func TestNormalizeRejectsPrivateAndLoopback(t *testing.T) {
	for _, host := range []string{"127.0.0.1", "10.0.0.1", "192.168.1.1", "::1"} {
		if _, err := Normalize(Input{Host: host, Port: "8080"}); err == nil {
			t.Fatalf("Normalize(%s) accepted an internal address", host)
		}
	}
}

func TestNormalizeRedactsPassword(t *testing.T) {
	p := Proxy{Scheme: "http", Host: "1.2.3.4", Port: 8080, Username: "alice", Password: "secret"}
	if got := p.Redacted(); got != "http://alice:***@1.2.3.4:8080" {
		t.Fatalf("Redacted = %q", got)
	}
}

func TestEnvKeepsLocalhostDirect(t *testing.T) {
	p := Proxy{Scheme: "http", Host: "1.2.3.4", Port: 8080}
	env := p.Env()
	if env["HTTPS_PROXY"] != "http://1.2.3.4:8080" {
		t.Fatalf("HTTPS_PROXY = %q", env["HTTPS_PROXY"])
	}
	if env["NO_PROXY"] != "127.0.0.1,localhost,::1" {
		t.Fatalf("NO_PROXY = %q", env["NO_PROXY"])
	}
}
