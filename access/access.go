//go:build linux

// Package access is who may reach a rack over the network, and how they
// prove it: named tokens with a role, kept as hashes in a file; the caller a
// request is marked with; and the TLS certificate the listener presents.
//
// It is ktestd's, made a package so that another rack program — krackd, or a
// lab's own — admits people exactly as ktestd does, from the same tokens file.
package access

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/trukeio/ktest/record"
)

// Role is what an authenticated name may do.
type Role int

const (
	View    Role = iota + 1 // read the streams, and disarm
	Operate                 // everything: lease, arm, transmit
)

func (r Role) String() string {
	switch r {
	case View:
		return "view"
	case Operate:
		return "operate"
	}
	return "none"
}

// ParseRole reads a role as a tokens file writes it.
func ParseRole(s string) (Role, error) {
	switch s {
	case "view":
		return View, nil
	case "operate":
		return Operate, nil
	}
	return 0, fmt.Errorf("role %q: a role is view or operate", s)
}

// Caller is who made a request, and through which listener.
type Caller struct {
	Name string // the token's name; "" on the local socket
	Role Role
	Via  record.Via
}

type callerKey struct{}

// CallerOf is who made r: the caller Local or Authenticated marked it with,
// or nobody.
func CallerOf(r *http.Request) Caller {
	c, _ := r.Context().Value(callerKey{}).(Caller)
	return c
}

// WithCaller is r, made by c.
func WithCaller(r *http.Request, c Caller) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), callerKey{}, c))
}

// Local marks every request on a Unix socket as the local operator's. The
// socket file's owner and group are its access control, so whoever reached it
// may operate, and has no name beyond the one they give a lease.
func Local(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(w, WithCaller(r, Caller{Role: Operate, Via: record.ViaUnix}))
	})
}

// Authenticated admits a request over the network only with a token ts
// holds, and marks it with that token's name and role. Everything behind it
// — control and streams alike — sees a named caller or nothing. realm is the
// program's name, as WWW-Authenticate gives it.
func Authenticated(ts *Tokens, realm string, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok, ok := Bearer(r)
		if !ok {
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm=%q`, realm))
			Error(w, http.StatusUnauthorized, 0, "this listener needs a token: Authorization: Bearer <token>")
			return
		}
		t, ok := ts.Lookup(tok)
		if !ok {
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm=%q, error="invalid_token"`, realm))
			Error(w, http.StatusUnauthorized, 0, "the token is not one this daemon admits")
			return
		}
		h.ServeHTTP(w, WithCaller(r, Caller{Name: t.Name, Role: t.Role, Via: record.ViaTLS}))
	})
}

// Error answers a request with a refusal as a rack gives one: the status, and
// a JSON body of the sentence and, when the request was recorded, its number.
func Error(w http.ResponseWriter, code int, seq uint32, format string, a ...any) {
	body := map[string]any{"error": fmt.Sprintf(format, a...)}
	if seq != 0 {
		body["seq"] = seq
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(body)
}

// Bearer is the token of an Authorization: Bearer header.
func Bearer(r *http.Request) (string, bool) {
	scheme, tok, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	tok = strings.TrimSpace(tok)
	return tok, ok && strings.EqualFold(scheme, "Bearer") && tok != ""
}

// A Token is one name the daemon admits over the network.
type Token struct {
	Name string
	Role Role
	hash [sha256.Size]byte
}

// Tokens is the daemon's tokens file, read once at start.
//
// The file holds hashes, never tokens, so reading it admits nobody: one line
// per name, "name role sha256-of-token", with # starting a comment. A token is
// 256 random bits, so a plain SHA-256 of it is as hard to reverse as the token
// is to guess, and needs no salt or stretching the way a password would.
type Tokens struct {
	list []Token
}

// LoadTokens reads a tokens file. A file anyone may write to is refused: it
// would let anyone admit themselves.
func LoadTokens(path string) (*Tokens, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if fi.Mode().Perm()&0o002 != 0 {
		return nil, fmt.Errorf("%s is writable by anyone, which would let anyone admit themselves", path)
	}
	return ParseTokens(f, path)
}

// ParseTokens reads a tokens file's contents; path is only for complaints.
func ParseTokens(r io.Reader, path string) (*Tokens, error) {
	ts := &Tokens{}
	sc := bufio.NewScanner(r)
	for line := 1; sc.Scan(); line++ {
		s, _, _ := strings.Cut(sc.Text(), "#")
		fields := strings.Fields(s)
		if len(fields) == 0 {
			continue
		}
		if len(fields) != 3 {
			return nil, fmt.Errorf("%s:%d: want \"name role sha256\", got %q", path, line, strings.TrimSpace(s))
		}
		t := Token{Name: fields[0]}
		if err := CheckName(t.Name); err != nil {
			return nil, fmt.Errorf("%s:%d: %w", path, line, err)
		}
		var err error
		if t.Role, err = ParseRole(fields[1]); err != nil {
			return nil, fmt.Errorf("%s:%d: %w", path, line, err)
		}
		h, err := hex.DecodeString(fields[2])
		if err != nil || len(h) != sha256.Size {
			return nil, fmt.Errorf("%s:%d: a token's hash is %d hex digits of SHA-256", path, line, 2*sha256.Size)
		}
		copy(t.hash[:], h)
		for _, o := range ts.list {
			switch {
			case o.Name == t.Name:
				return nil, fmt.Errorf("%s:%d: %q is named twice", path, line, t.Name)
			case o.hash == t.hash:
				return nil, fmt.Errorf("%s:%d: %q has the same token as %q", path, line, t.Name, o.Name)
			}
		}
		ts.list = append(ts.list, t)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if len(ts.list) == 0 {
		return nil, fmt.Errorf("%s admits nobody", path)
	}
	return ts, nil
}

// CheckName refuses a name the recording could not carry, or could not list:
// it is written into every decision its bearer makes, and the list of names is
// written into the recording as "name:role, name:role".
func CheckName(name string) error {
	switch {
	case len(name) > record.HolderMax:
		return fmt.Errorf("name %q is longer than %d bytes", name, record.HolderMax)
	case !utf8.ValidString(name):
		return fmt.Errorf("name %q is not UTF-8", name)
	case strings.ContainsAny(name, ":,#"):
		return fmt.Errorf("name %q: a name may not contain ':', ',' or '#'", name)
	case strings.IndexFunc(name, func(r rune) bool { return unicode.IsSpace(r) || !unicode.IsPrint(r) }) >= 0:
		return fmt.Errorf("name %q: a name is printable and has no spaces", name)
	}
	return nil
}

// Lookup finds the name a token belongs to. Every entry is compared, and in
// constant time, so the answer's timing says nothing about which name, if
// any, came close.
func (ts *Tokens) Lookup(tok string) (Token, bool) {
	sum := sha256.Sum256([]byte(tok))
	var found Token
	ok := false
	for _, t := range ts.list {
		if subtle.ConstantTimeCompare(sum[:], t.hash[:]) == 1 {
			found, ok = t, true
		}
	}
	return found, ok
}

// String is the names and their roles, for the recording: never the hashes.
func (ts *Tokens) String() string {
	var s []string
	for _, t := range ts.list {
		s = append(s, t.Name+":"+t.Role.String())
	}
	slices.Sort(s)
	return strings.Join(s, ", ")
}

// PrintNewToken makes a token for "name:role". The token goes to errw, to be
// handed to its client and never stored; the line that admits it goes to out,
// so that `ktestd -new-token rolf:operate >> tokens` appends the hash alone.
// prog is the program's name, as the message to errw gives it.
func PrintNewToken(out, errw io.Writer, prog, spec string) error {
	name, r, ok := strings.Cut(spec, ":")
	if !ok {
		return errors.New(`-new-token takes name:role, e.g. rolf:operate`)
	}
	if err := CheckName(name); err != nil {
		return err
	}
	role, err := ParseRole(r)
	if err != nil {
		return err
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return err
	}
	tok := hex.EncodeToString(b)
	sum := sha256.Sum256([]byte(tok))
	fmt.Fprintf(errw, "%s: the token for %s (%s), shown once; the daemon keeps only its hash:\n%s\n", prog, name, role, tok)
	_, err = fmt.Fprintf(out, "%s %s %x\n", name, role, sum)
	return err
}
