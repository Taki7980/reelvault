package cookies

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// sealedHeader is the first line of a login file whose cookies are encrypted.
const sealedHeader = "# ReelVault encrypted login v1"

// ErrSealed means a saved login was encrypted by another user account or on another computer.
var ErrSealed = errors.New("this saved login can only be opened by the Windows user who created it. Sign in again")

// Netscape writes the jar in the cookies.txt format other tools read.
func (j *Jar) Netscape() string {
	var b strings.Builder
	b.WriteString("# Netscape HTTP Cookie File\n# Anyone with this file can use your Instagram account. Keep it private.\n\n")
	if j == nil {
		return b.String()
	}
	flag := map[bool]string{true: "TRUE", false: "FALSE"}
	for _, c := range j.Cookies {
		if c.Name == "" || strings.ContainsAny(c.Name+c.Value+c.Domain+c.Path, "\r\n") {
			continue
		}
		prefix := ""
		if c.HttpOnly {
			prefix = "#HttpOnly_"
		}
		path := c.Path
		if path == "" {
			path = "/"
		}
		sub := c.IncludeSubdomains || strings.HasPrefix(c.Domain, ".")
		fmt.Fprintf(&b, "%s%s\t%s\t%s\t%s\t%d\t%s\t%s\n", prefix, c.Domain, flag[sub], path, flag[c.Secure], max(c.Expires, 0), c.Name, c.Value)
	}
	return b.String()
}

// WriteNetscape stores the jar as a readable cookies.txt, for use with other tools.
func WriteNetscape(path string, j *Jar) error {
	return writePrivate(path, []byte(j.Netscape()))
}

// SaveLogin stores the jar for ReelVault's own use: encrypted where the system offers it
// (see EncryptsLogin), and otherwise as a file only its owner can read.
func SaveLogin(path string, j *Jar) error {
	data := []byte(j.Netscape())
	if EncryptsLogin {
		sealed, err := seal(data)
		if err != nil {
			return fmt.Errorf("encrypt login: %w", err)
		}
		data = []byte(sealedHeader + "\n" + base64.StdEncoding.EncodeToString(sealed) + "\n")
	}
	return writePrivate(path, data)
}

// openLogin returns the cookies.txt text of a login file, decrypting it if needed.
func openLogin(raw []byte) ([]byte, error) {
	body, sealed := strings.CutPrefix(string(raw), sealedHeader)
	if !sealed {
		return raw, nil
	}
	data, err := base64.StdEncoding.DecodeString(strings.TrimSpace(body))
	if err != nil {
		return nil, errors.New("this saved login is damaged. Sign in again")
	}
	plain, err := unseal(data)
	if err != nil {
		return nil, ErrSealed
	}
	return plain, nil
}

func writePrivate(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".login-*.tmp") // created with 0600
	if err != nil {
		return err
	}
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Sync()
	}
	if cErr := tmp.Close(); err == nil {
		err = cErr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
	}
	return err
}

// renewable lists the cookies Instagram replaces while a login is used.
var renewable = []string{"sessionid", "ds_user_id", "csrftoken", "rur", "mid", "ig_did", "datr"}

// Renewed returns the jar with the newer values a response carried. Deletions are ignored: a refused
// request can carry them while the login still works. The jar itself is never changed, because other
// requests may be reading it.
func (j *Jar) Renewed(fresh []*http.Cookie) *Jar {
	if j == nil {
		return nil
	}
	out := j
	for _, f := range fresh {
		gone := f.MaxAge < 0 || (!f.Expires.IsZero() && f.Expires.Before(time.Now()))
		if gone || f.Value == "" || f.Value == `""` || f.Value == "deleted" || !slices.Contains(renewable, f.Name) {
			continue
		}
		if f.Name == "ds_user_id" && f.Value != j.DSUserID() {
			return j // an answer for another account
		}
		expires := int64(0)
		if f.MaxAge > 0 {
			expires = time.Now().Unix() + int64(f.MaxAge)
		} else if !f.Expires.IsZero() {
			expires = f.Expires.Unix()
		}
		at := slices.IndexFunc(out.Cookies, func(c Cookie) bool { return strings.EqualFold(c.Name, f.Name) })
		if at >= 0 && out.Cookies[at].Value == f.Value {
			continue
		}
		if out == j {
			clone := *j
			clone.Cookies = slices.Clone(j.Cookies)
			out = &clone
		}
		if at >= 0 {
			out.Cookies[at].Value = f.Value
			out.Cookies[at].Expires = expires
			continue
		}
		out.Cookies = append(out.Cookies, Cookie{
			Domain: ".instagram.com", IncludeSubdomains: true, Path: "/",
			Name: f.Name, Value: f.Value, Secure: true, HttpOnly: f.HttpOnly, Expires: expires,
		})
	}
	if out != j {
		out.ExpiresAt = computeExpiresAt(out.Cookies)
	}
	return out
}
