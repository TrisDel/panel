package blocklist

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

/* Parsed as it arrives (1.189.0). The same sorted set as before, duplicates
 * gone; a line longer than the old 64KB no longer stops the reading and
 * loses what follows; and a download that breaks off midway is an error,
 * not a shorter list. */
func TestAListIsParsedAsItArrives(t *testing.T) {
	got, err := ParseErr(strings.NewReader("b.example\n0.0.0.0 a.example\nb.example\n# c.example\nA.Example.\n"))
	if err != nil || strings.Join(got, ",") != "a.example,b.example" {
		t.Errorf("the set: %v %v", got, err)
	}
	long := strings.Repeat("x", 200<<10) + "\n"
	got, err = ParseErr(strings.NewReader("a.example\n" + long + "z.example\n"))
	if err != nil || strings.Join(got, ",") != "a.example,z.example" {
		t.Errorf("past a long line: %v %v", got, err)
	}
	broken := io.MultiReader(strings.NewReader("a.example\nb.example\n"), errReader{})
	if _, err := ParseErr(broken); err == nil {
		t.Error("a download that broke off read as the whole list")
	}

	// Through Fetch: a body cut short is an error; one past the cap is ErrTooLarge.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cut":
			w.Header().Set("Content-Length", "1000")
			io.WriteString(w, "a.example\nb.example\n") // and the connection ends
		case "/big":
			chunk := strings.Repeat("0.0.0.0 a.example\n", 1<<14)
			for n := 0; n <= MaxBytes; n += len(chunk) {
				io.WriteString(w, chunk)
			}
		default:
			io.WriteString(w, "b.example\na.example\n")
		}
	}))
	defer srv.Close()
	if res, err := Fetch(context.Background(), srv.Client(), srv.URL+"/ok", "", ""); err != nil || strings.Join(res.Domains, ",") != "a.example,b.example" {
		t.Errorf("a list: %v %v", res.Domains, err)
	}
	if res, err := Fetch(context.Background(), srv.Client(), srv.URL+"/cut", "", ""); err == nil {
		t.Errorf("a download cut short was taken: %v", res.Domains)
	}
	if _, err := Fetch(context.Background(), srv.Client(), srv.URL+"/big", "", ""); !errors.Is(err, ErrTooLarge) {
		t.Errorf("past the cap: %v", err)
	}

	// Written as it goes, the same bytes as Render.
	var b strings.Builder
	if err := RenderTo(&b, "x", []string{"a.example", "b.example"}); err != nil || b.String() != Render("x", []string{"a.example", "b.example"}) ||
		!strings.Contains(b.String(), "address=/b.example/\n") {
		t.Errorf("rendered: %q %v", b.String(), err)
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("connection reset") }
