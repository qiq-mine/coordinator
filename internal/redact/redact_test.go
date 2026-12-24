package redact

import (
	"strings"
	"testing"
)

func TestScrub_SecretsAndPatterns(t *testing.T) {
	s := NewScrubber()
	s.Register("my-super-secret-value")
	s.Register("short") // < 6 bytes must be ignored

	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "registered secret replaced",
			in:   "token=my-super-secret-value ok",
			want: "token=[REDACTED] ok",
		},
		{
			name: "short secret ignored",
			in:   "a short story",
			want: "a short story",
		},
		{
			name: "bearer header",
			in:   "Authorization: Bearer eyJhbGciOiJIUzI1NiJ9.payload.sig",
			want: "Authorization: Bearer [REDACTED]",
		},
		{
			name: "gitlab pat",
			in:   "clone https://oauth2:glpat-1234567890abcdef@gitlab.internal/repo.git",
			want: "clone https://oauth2:[REDACTED]@gitlab.internal/repo.git",
		},
		{
			name: "openai-style sk key",
			in:   "apiKey=sk-proj1234567890abcdef1234",
			want: "apiKey=[REDACTED]",
		},
		{
			name: "pem private key block",
			in:   "before\n-----BEGIN OPENSSH PRIVATE KEY-----\nabc\ndef\n-----END OPENSSH PRIVATE KEY-----\nafter",
			want: "before\n[REDACTED]\nafter",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := s.Scrub(tc.in)
			if got != tc.want {
				t.Errorf("Scrub(%q)\n got: %q\nwant: %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestScrub_ConcurrentRegisterAndScrub(t *testing.T) {
	s := NewScrubber()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 100; i++ {
			s.Register("concurrent-secret-token")
		}
	}()
	for i := 0; i < 100; i++ {
		_ = s.Scrub("value=concurrent-secret-token")
	}
	<-done
	if got := s.Scrub("value=concurrent-secret-token"); strings.Contains(got, "concurrent-secret-token") {
		t.Fatalf("expected secret to be redacted, got %q", got)
	}
}

func TestTailLines_TruncatesByBytesAndLines(t *testing.T) {
	lines := make([]string, 0, 20)
	for i := 1; i <= 20; i++ {
		lines = append(lines, "line-"+string(rune('a'+(i-1))))
	}
	input := strings.Join(lines, "\n")

	got := TailLines(input, 5, 1024)
	wantLines := lines[15:]
	if got != strings.Join(wantLines, "\n") {
		t.Errorf("TailLines(5 lines) = %q, want %q", got, strings.Join(wantLines, "\n"))
	}

	gotBytes := TailLines(strings.Repeat("x", 100)+"\n"+strings.Repeat("y", 20), 10, 25)
	if len(gotBytes) > 25 {
		t.Errorf("TailLines(maxBytes=25) returned %d bytes: %q", len(gotBytes), gotBytes)
	}
}
