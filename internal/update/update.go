// Package update replaces this agent's binaries with a newer signed release.
//
// # What is trusted
//
// One thing: a signature over checksums.txt, made with a key that never leaves the
// maintainer's machine and checked against the public half compiled into this
// binary (releaseKeys). The checksum alone is not that — it is published beside the
// archive, so whoever can publish a release can publish a matching digest, and an
// agent that installed on the digest would hand every workstation, and every
// credential it forwards, to whoever took the repository. Neither the tag, the
// redirect nor the host the archive is served from is evidence of anything.
//
// # What it knows
//
// Nothing about the agent. It takes a version, a platform and a path; the proxy
// decides whether it runs and the command decides when to restart.
package update

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// DefaultBase is where the releases are published.
const DefaultBase = "https://github.com/neverseen-ai/neverseen-agent"

// The bounds on what is read from the network. Each is counted on the bytes
// received, never on a length the server declares.
const (
	maxChecksums = 1 << 20
	maxSignature = 1 << 10
	maxArchive   = 256 << 20
	// maxBinary bounds one binary as it is inflated out of the archive: the digest
	// covers the compressed bytes, and says nothing about what they expand to.
	maxBinary = 256 << 20
)

// ErrNotARelease means the running binary carries no release version — a build
// from a checkout — and is never replaced: there is no saying which release is
// newer than a working tree.
var ErrNotARelease = errors.New("this build is not a release, so it is not updated")

// ErrUnsigned means the release is published and its signature is not there yet.
// It is the ordinary state between the CI publishing a release and the maintainer
// signing it, so a caller reports it quietly and asks again later.
var ErrUnsigned = errors.New("the release is not signed yet")

// Updater replaces one installation.
type Updater struct {
	// Base is the repository's URL. It must be https.
	Base string
	// Transport is how the network is reached; nil for the default.
	Transport http.RoundTripper
	// Keys are the public keys a release may be signed with. More than one only
	// while a key is being replaced: a binary that trusted one key alone could never
	// be moved to the next.
	Keys []ed25519.PublicKey

	// Current is the version of the running binary.
	Current string
	// OS and Arch name the archive to fetch. Fields, not runtime.GOOS, so the
	// Windows archive is read on every runner.
	OS, Arch string
	// Binary is the agent's own executable. The icon is looked for beside it.
	Binary string

	// Probe runs a binary and reports the version it prints. Nil for the real one.
	Probe func(ctx context.Context, path string) (string, error)
}

// Apply installs the latest release when it is newer than the running one, and
// reports the version installed — "" when there was nothing to do.
//
// A version and an error together mean the agent was replaced and the icon beside
// it was not.
func (u *Updater) Apply(ctx context.Context) (string, error) {
	current, ok := parseVersion(u.Current)
	if !ok {
		return "", ErrNotARelease
	}
	if !strings.HasPrefix(u.Base, "https://") {
		return "", fmt.Errorf("refusing to update from %q: not https", u.Base)
	}

	tag, err := u.latest(ctx)
	if err != nil {
		return "", err
	}
	latest, ok := parseVersion(tag)
	if !ok {
		return "", fmt.Errorf("the latest release is tagged %q, which is not a version", tag)
	}
	// Strictly newer, and it is the defence against being served an old release
	// again: every release ever signed stays validly signed, so the signature
	// cannot tell a known-vulnerable one from the current one.
	if !latest.newerThan(current) {
		return "", nil
	}

	base := u.Base + "/releases/download/" + tag
	sums, err := u.get(ctx, base+"/checksums.txt", maxChecksums)
	if err != nil {
		return "", err
	}
	sig, err := u.get(ctx, base+"/checksums.txt.sig", maxSignature)
	if errors.Is(err, errNotFound) {
		return "", fmt.Errorf("%s: %w", tag, ErrUnsigned)
	}
	if err != nil {
		return "", err
	}
	if !signed(u.Keys, sums, sig) {
		return "", fmt.Errorf("%s: the signature on checksums.txt is not the release key's; refusing to install it", tag)
	}

	// The name carries the version, and the name is looked up in the signed list —
	// which is what binds the version to the signature. A list signed for one
	// release cannot vouch for an archive of another.
	archive := fmt.Sprintf("neverseen_%s_%s_%s.tar.gz", strings.TrimPrefix(tag, "v"), u.OS, u.Arch)
	if u.OS == "windows" {
		archive = strings.TrimSuffix(archive, ".tar.gz") + ".zip"
	}
	want, ok := digestOf(sums, archive)
	if !ok {
		return "", fmt.Errorf("%s is not listed in the signed checksums; refusing to install it", archive)
	}
	raw, err := u.get(ctx, base+"/"+archive, maxArchive)
	if err != nil {
		return "", err
	}
	if got := sha256.Sum256(raw); hex.EncodeToString(got[:]) != want {
		return "", fmt.Errorf("%s does not match its signed checksum; refusing to install it", archive)
	}

	return tag, u.install(ctx, raw, strings.TrimPrefix(tag, "v"))
}

// install writes the binaries the archive holds over the ones installed.
func (u *Updater) install(ctx context.Context, archive []byte, version string) error {
	dir := filepath.Dir(u.Binary)
	agent := filepath.Base(u.Binary)
	tray := "neverseen-tray" + filepath.Ext(agent)

	wanted := []string{agent}
	// The icon only where one is installed: an archive carrying one is not a
	// reason to put it on a workstation that was set up without.
	if _, err := os.Stat(filepath.Join(dir, tray)); err == nil {
		wanted = append(wanted, tray)
	}

	found, err := extract(archive, u.OS == "windows", wanted)
	if err != nil {
		return err
	}
	if found[agent] == nil {
		return fmt.Errorf("the archive holds no %s", agent)
	}

	// Each binary is written under a second name and moved over the first, never
	// written in place: a write in place is a half-written agent if it is
	// interrupted, a "text file busy" on Linux, and on macOS a process killed at
	// its next start because the kernel remembers the signature of the file it
	// replaced.
	for _, name := range wanted {
		if found[name] == nil {
			continue
		}
		if err := os.WriteFile(filepath.Join(dir, name+".new"), found[name], 0o755); err != nil {
			return fmt.Errorf("write the new %s: %w", name, err)
		}
	}

	// Run before it replaces anything. An agent that does not start is every tool
	// on this workstation pointed at a port nothing answers on, and the binary that
	// could have fetched the fix is the one that was just replaced.
	probe := u.Probe
	if probe == nil {
		probe = runVersion
	}
	got, err := probe(ctx, filepath.Join(dir, agent+".new"))
	if err != nil {
		return fmt.Errorf("the new agent does not run, so it was not installed: %w", err)
	}
	if got != version {
		return fmt.Errorf("the new agent says it is %q, not %q, so it was not installed", got, version)
	}

	if err := swap(filepath.Join(dir, agent)); err != nil {
		return err
	}
	if found[tray] != nil {
		if err := swap(filepath.Join(dir, tray)); err != nil {
			return fmt.Errorf("the agent was updated and the icon was not: %w", err)
		}
	}
	return nil
}

// swap moves path+".new" over path, keeping what was there as path+".old".
//
// Renames, because a running executable can be renamed on every platform and can
// be overwritten on none of them safely. The previous binary is kept: it is the way
// back for somebody whose new agent starts and then misbehaves.
func swap(path string) error {
	// Removed first: Windows refuses to rename over an existing file.
	if err := os.Remove(path + ".old"); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove the binary kept from the last update: %w", err)
	}
	if err := os.Rename(path, path+".old"); err != nil {
		return fmt.Errorf("set the running binary aside: %w", err)
	}
	if err := os.Rename(path+".new", path); err != nil {
		// Put back, or the next start finds no agent at all.
		_ = os.Rename(path+".old", path)
		return fmt.Errorf("put the new binary in place: %w", err)
	}
	return nil
}

// runVersion asks a binary for its version.
func runVersion(ctx context.Context, path string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, "version").Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// latest reads the newest tag off the redirect on /releases/latest.
//
// The redirect and not the REST API, for the reason install.sh gives: anonymous API
// calls are capped per address, and behind a company NAT that budget is somebody
// else's.
func (u *Updater) latest(ctx context.Context) (string, error) {
	client := &http.Client{
		Transport: u.Transport,
		Timeout:   30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, u.Base+"/releases/latest", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("ask for the latest release: %w", err)
	}
	_ = resp.Body.Close()

	// A repository with no release redirects to /releases, which has no tag in it.
	_, tag, found := strings.Cut(resp.Header.Get("Location"), "/releases/tag/")
	if !found || tag == "" {
		return "", fmt.Errorf("could not work out the latest release (status %d)", resp.StatusCode)
	}
	return tag, nil
}

// userAgent names the program and nothing else: no version, no machine, no
// identity. This is a request the agent makes on its own, and it must say nothing
// about who is running it.
const userAgent = "neverseen-updater"

var errNotFound = errors.New("not found")

// get fetches one release file, refusing more than limit bytes.
func (u *Updater) get(ctx context.Context, url string, limit int64) ([]byte, error) {
	client := &http.Client{
		Transport: u.Transport,
		Timeout:   10 * time.Minute,
		// A release file is served from another host through a redirect, and a
		// redirect must not be a way down to plain http.
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if req.URL.Scheme != "https" {
				return fmt.Errorf("refusing a redirect to %s", req.URL.Scheme)
			}
			if len(via) >= 10 {
				return errors.New("too many redirects")
			}
			return nil
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("download %s: %w", url, err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("download %s: %w", url, errNotFound)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download %s: status %d", url, resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("download %s: %w", url, err)
	}
	if int64(len(raw)) > limit {
		return nil, fmt.Errorf("download %s: larger than %d bytes", url, limit)
	}
	return raw, nil
}

// signed reports whether sig — base64, as the signing tool writes it — is a
// signature of message under any of keys.
func signed(keys []ed25519.PublicKey, message, sig []byte) bool {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(sig)))
	if err != nil {
		return false
	}
	for _, key := range keys {
		if len(key) == ed25519.PublicKeySize && ed25519.Verify(key, message, raw) {
			return true
		}
	}
	return false
}

// digestOf looks a file up in a checksums list, by its whole name.
func digestOf(sums []byte, name string) (string, bool) {
	for line := range strings.Lines(string(sums)) {
		fields := strings.Fields(line)
		// The leading * is how the coreutils format marks a binary read.
		if len(fields) == 2 && strings.TrimPrefix(fields[1], "*") == name {
			return strings.ToLower(fields[0]), true
		}
	}
	return "", false
}

// extract reads the named files out of a release archive, into memory.
//
// Only entries at the archive's root under exactly these names are taken, and each
// is written by the caller to a path of its own choosing — so a name an archive
// carries never decides where anything lands.
func extract(archive []byte, isZip bool, names []string) (map[string][]byte, error) {
	found := map[string][]byte{}
	wanted := func(name string) bool {
		for _, n := range names {
			if n == name {
				return true
			}
		}
		return false
	}
	read := func(name string, r io.Reader) error {
		raw, err := io.ReadAll(io.LimitReader(r, maxBinary+1))
		if err != nil {
			return fmt.Errorf("unpack %s: %w", name, err)
		}
		if len(raw) > maxBinary {
			return fmt.Errorf("unpack %s: larger than %d bytes", name, maxBinary)
		}
		found[name] = raw
		return nil
	}

	if isZip {
		zr, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
		if err != nil {
			return nil, fmt.Errorf("read the archive: %w", err)
		}
		for _, f := range zr.File {
			if !wanted(f.Name) || !f.Mode().IsRegular() {
				continue
			}
			rc, err := f.Open()
			if err != nil {
				return nil, fmt.Errorf("unpack %s: %w", f.Name, err)
			}
			err = read(f.Name, rc)
			_ = rc.Close()
			if err != nil {
				return nil, err
			}
		}
		return found, nil
	}

	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil, fmt.Errorf("read the archive: %w", err)
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return found, nil
		}
		if err != nil {
			return nil, fmt.Errorf("read the archive: %w", err)
		}
		if !wanted(h.Name) || h.Typeflag != tar.TypeReg {
			continue
		}
		if err := read(h.Name, tr); err != nil {
			return nil, err
		}
	}
}

// version is a release version: three numbers and nothing else.
type version [3]int

// parseVersion reads "1.2.3" or "v1.2.3". Anything else — "dev", a snapshot's
// "0.3.1-next", a `git describe` suffix — is not a release.
func parseVersion(s string) (version, bool) {
	var v version
	parts := strings.Split(strings.TrimPrefix(s, "v"), ".")
	if len(parts) != len(v) {
		return v, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 || strconv.Itoa(n) != p {
			return v, false
		}
		v[i] = n
	}
	return v, true
}

func (v version) newerThan(o version) bool {
	for i := range v {
		if v[i] != o[i] {
			return v[i] > o[i]
		}
	}
	return false
}
