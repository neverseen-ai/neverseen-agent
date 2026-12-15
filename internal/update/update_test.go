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
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// release is one published release, as a test server serves it.
type release struct {
	tag   string
	files map[string][]byte // served under /releases/download/<tag>/
}

// tarGz builds a release archive holding the named files.
func tarGz(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func zipOf(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// sumsFor lists an archive the way goreleaser's checksums.txt does.
func sumsFor(name string, archive []byte) []byte {
	sum := sha256.Sum256(archive)
	return []byte(hex.EncodeToString(sum[:]) + "  " + name + "\n")
}

func sign(key ed25519.PrivateKey, message []byte) []byte {
	return []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(key, message)) + "\n")
}

// fixture is an installation, a signing key and a server publishing one release.
type fixture struct {
	updater *Updater
	key     ed25519.PrivateKey
	rel     *release
	dir     string
	hits    map[string]int
}

// newFixture installs "old" binaries as version current and publishes nothing yet.
func newFixture(t *testing.T, current string) *fixture {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{key: priv, rel: &release{}, dir: t.TempDir(), hits: map[string]int{}}

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.hits[r.URL.Path]++
		if r.URL.Path == "/releases/latest" {
			if f.rel.tag == "" {
				http.Redirect(w, r, "/releases", http.StatusFound)
				return
			}
			http.Redirect(w, r, "/releases/tag/"+f.rel.tag, http.StatusFound)
			return
		}
		name, ok := strings.CutPrefix(r.URL.Path, "/releases/download/"+f.rel.tag+"/")
		if body, found := f.rel.files[name]; ok && found {
			_, _ = w.Write(body)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)

	for _, name := range []string{"neverseen", "neverseen-tray"} {
		if err := os.WriteFile(filepath.Join(f.dir, name), []byte("old "+name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	f.updater = &Updater{
		Base:      srv.URL,
		Transport: srv.Client().Transport,
		Keys:      []ed25519.PublicKey{pub},
		Current:   current,
		OS:        "linux",
		Arch:      "amd64",
		Binary:    filepath.Join(f.dir, "neverseen"),
		// The file's content stands for the version it would print.
		Probe: func(_ context.Context, path string) (string, error) {
			raw, err := os.ReadFile(path)
			return strings.TrimPrefix(string(raw), "agent "), err
		},
	}
	return f
}

// publish serves a signed release of the given version, for linux/amd64.
func (f *fixture) publish(t *testing.T, version string) {
	t.Helper()
	name := "neverseen_" + version + "_linux_amd64.tar.gz"
	archive := tarGz(t, map[string]string{
		"neverseen":      "agent " + version,
		"neverseen-tray": "tray " + version,
		"README.md":      "not a binary",
	})
	sums := sumsFor(name, archive)
	f.rel.tag = "v" + version
	f.rel.files = map[string][]byte{
		name:                archive,
		"checksums.txt":     sums,
		"checksums.txt.sig": sign(f.key, sums),
	}
}

func (f *fixture) installed(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(f.dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// untouched fails unless the installation is exactly what newFixture wrote.
func (f *fixture) untouched(t *testing.T) {
	t.Helper()
	for _, name := range []string{"neverseen", "neverseen-tray"} {
		if got := f.installed(t, name); got != "old "+name {
			t.Errorf("%s was replaced by %q", name, got)
		}
	}
}

func TestASignedNewerReleaseReplacesBothBinaries(t *testing.T) {
	f := newFixture(t, "0.3.0")
	f.publish(t, "0.4.0")

	tag, err := f.updater.Apply(t.Context())
	if err != nil || tag != "v0.4.0" {
		t.Fatalf("Apply = %q, %v; want v0.4.0", tag, err)
	}
	if got := f.installed(t, "neverseen"); got != "agent 0.4.0" {
		t.Errorf("the agent is %q", got)
	}
	if got := f.installed(t, "neverseen-tray"); got != "tray 0.4.0" {
		t.Errorf("the icon is %q", got)
	}
	// The way back.
	if got := f.installed(t, "neverseen.old"); got != "old neverseen" {
		t.Errorf("the previous agent was kept as %q", got)
	}
	info, err := os.Stat(filepath.Join(f.dir, "neverseen"))
	if err != nil || info.Mode().Perm()&0o100 == 0 {
		t.Errorf("the new agent is not executable: %v, %v", info.Mode(), err)
	}
}

// A second update has to get past the .old the first one left.
func TestAnUpdateFollowsAnUpdate(t *testing.T) {
	f := newFixture(t, "0.3.0")
	f.publish(t, "0.4.0")
	if _, err := f.updater.Apply(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.updater.Current = "0.4.0"
	f.publish(t, "0.5.0")
	if tag, err := f.updater.Apply(t.Context()); err != nil || tag != "v0.5.0" {
		t.Fatalf("Apply = %q, %v", tag, err)
	}
	if got := f.installed(t, "neverseen.old"); got != "agent 0.4.0" {
		t.Errorf("the previous agent was kept as %q", got)
	}
}

func TestTheIconIsNotAddedWhereNoneWasInstalled(t *testing.T) {
	f := newFixture(t, "0.3.0")
	if err := os.Remove(filepath.Join(f.dir, "neverseen-tray")); err != nil {
		t.Fatal(err)
	}
	f.publish(t, "0.4.0")
	if _, err := f.updater.Apply(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(f.dir, "neverseen-tray")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("an icon was installed: %v", err)
	}
}

// Every release ever signed stays validly signed, so only the comparison stops an
// old one being served again.
func TestAReleaseThatIsNotNewerIsNeverInstalled(t *testing.T) {
	for _, published := range []string{"0.3.0", "0.2.9", "0.2.10"} {
		f := newFixture(t, "0.3.0")
		f.publish(t, published)
		tag, err := f.updater.Apply(t.Context())
		if err != nil || tag != "" {
			t.Errorf("%s over 0.3.0: Apply = %q, %v; want nothing", published, tag, err)
		}
		f.untouched(t)
		if f.hits["/releases/download/v"+published+"/checksums.txt"] != 0 {
			t.Errorf("%s: something was downloaded for a release that is not newer", published)
		}
	}
}

func TestABuildThatIsNotAReleaseAsksNothing(t *testing.T) {
	for _, current := range []string{"dev", "0.3.1-next", "v0.3.0-4-gabc1234", "0.3", "1.02.3", ""} {
		f := newFixture(t, current)
		f.publish(t, "9.0.0")
		if _, err := f.updater.Apply(t.Context()); !errors.Is(err, ErrNotARelease) {
			t.Errorf("%q: Apply = %v; want ErrNotARelease", current, err)
		}
		if len(f.hits) != 0 {
			t.Errorf("%q: the network was asked: %v", current, f.hits)
		}
	}
}

func TestAReleaseNotSignedYetIsReportedAsThat(t *testing.T) {
	f := newFixture(t, "0.3.0")
	f.publish(t, "0.4.0")
	delete(f.rel.files, "checksums.txt.sig")

	tag, err := f.updater.Apply(t.Context())
	if tag != "" || !errors.Is(err, ErrUnsigned) {
		t.Fatalf("Apply = %q, %v; want ErrUnsigned", tag, err)
	}
	f.untouched(t)
	// And the archive is not fetched on the strength of a digest nobody signed.
	if f.hits["/releases/download/v0.4.0/neverseen_0.4.0_linux_amd64.tar.gz"] != 0 {
		t.Error("the archive of an unsigned release was downloaded")
	}
}

// What whoever controls the repository, and not the key, can publish.
func TestWhatTheReleaseKeyDidNotSignIsRefused(t *testing.T) {
	_, stranger, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	const name = "neverseen_0.4.0_linux_amd64.tar.gz"

	cases := map[string]func(t *testing.T, f *fixture){
		"a signature by another key": func(_ *testing.T, f *fixture) {
			f.rel.files["checksums.txt.sig"] = sign(stranger, f.rel.files["checksums.txt"])
		},
		"a signature that is not one": func(_ *testing.T, f *fixture) {
			f.rel.files["checksums.txt.sig"] = []byte("not base64 at all\n")
		},
		"another archive under matching checksums, signature left": func(t *testing.T, f *fixture) {
			evil := tarGz(t, map[string]string{"neverseen": "agent 0.4.0", "neverseen-tray": "evil"})
			f.rel.files[name] = evil
			f.rel.files["checksums.txt"] = sumsFor(name, evil)
		},
		"another archive under the signed checksums": func(t *testing.T, f *fixture) {
			f.rel.files[name] = tarGz(t, map[string]string{"neverseen": "agent 0.4.0", "neverseen-tray": "evil"})
		},
		// A list signed for one release cannot vouch for another's archive: the
		// name carries the version.
		"an older release's signed files under a newer tag": func(_ *testing.T, f *fixture) {
			f.rel.tag = "v0.5.0"
		},
	}
	for label, tamper := range cases {
		t.Run(label, func(t *testing.T) {
			f := newFixture(t, "0.3.0")
			f.publish(t, "0.4.0")
			tamper(t, f)
			tag, err := f.updater.Apply(t.Context())
			if err == nil || tag != "" {
				t.Fatalf("Apply = %q, %v; want a refusal", tag, err)
			}
			if errors.Is(err, ErrUnsigned) {
				t.Errorf("refused as merely unsigned, which a caller reports quietly: %v", err)
			}
			f.untouched(t)
		})
	}
}

// An agent that does not start is every tool on the workstation pointed at nothing,
// so the new binary runs before it replaces anything.
func TestABinaryThatDoesNotRunIsNotInstalled(t *testing.T) {
	t.Run("it fails", func(t *testing.T) {
		f := newFixture(t, "0.3.0")
		f.publish(t, "0.4.0")
		f.updater.Probe = func(context.Context, string) (string, error) {
			return "", errors.New("exec format error")
		}
		if tag, err := f.updater.Apply(t.Context()); err == nil {
			t.Fatalf("Apply = %q, nil; want an error", tag)
		}
		f.untouched(t)
	})
	t.Run("it reports another version", func(t *testing.T) {
		f := newFixture(t, "0.3.0")
		f.publish(t, "0.4.0")
		f.updater.Probe = func(context.Context, string) (string, error) { return "0.3.0", nil }
		if tag, err := f.updater.Apply(t.Context()); err == nil {
			t.Fatalf("Apply = %q, nil; want an error", tag)
		}
		f.untouched(t)
	})
}

func TestTheWindowsArchiveIsAZip(t *testing.T) {
	f := newFixture(t, "0.3.0")
	for _, name := range []string{"neverseen", "neverseen-tray"} {
		if err := os.Rename(filepath.Join(f.dir, name), filepath.Join(f.dir, name+".exe")); err != nil {
			t.Fatal(err)
		}
	}
	f.updater.OS, f.updater.Binary = "windows", filepath.Join(f.dir, "neverseen.exe")

	const name = "neverseen_0.4.0_windows_amd64.zip"
	archive := zipOf(t, map[string]string{"neverseen.exe": "agent 0.4.0", "neverseen-tray.exe": "tray 0.4.0"})
	sums := sumsFor(name, archive)
	f.rel.tag = "v0.4.0"
	f.rel.files = map[string][]byte{name: archive, "checksums.txt": sums, "checksums.txt.sig": sign(f.key, sums)}

	if tag, err := f.updater.Apply(t.Context()); err != nil || tag != "v0.4.0" {
		t.Fatalf("Apply = %q, %v", tag, err)
	}
	if got := f.installed(t, "neverseen.exe"); got != "agent 0.4.0" {
		t.Errorf("the agent is %q", got)
	}
	if got := f.installed(t, "neverseen-tray.exe"); got != "tray 0.4.0" {
		t.Errorf("the icon is %q", got)
	}
}

func TestNothingIsFetchedOverPlainHTTP(t *testing.T) {
	f := newFixture(t, "0.3.0")
	f.publish(t, "0.4.0")
	f.updater.Base = strings.Replace(f.updater.Base, "https://", "http://", 1)
	if _, err := f.updater.Apply(t.Context()); err == nil {
		t.Fatal("an http base was accepted")
	}
	if len(f.hits) != 0 {
		t.Errorf("the network was asked: %v", f.hits)
	}
}

func TestARepositoryWithNoReleaseIsAnErrorNotAnUpdate(t *testing.T) {
	f := newFixture(t, "0.3.0")
	if tag, err := f.updater.Apply(t.Context()); err == nil || tag != "" {
		t.Fatalf("Apply = %q, %v; want an error", tag, err)
	}
}

// The keys compiled in must decode: one that did not would refuse every release
// and call the signature wrong.
func TestTheReleaseKeysDecode(t *testing.T) {
	if len(ReleaseKeys()) == 0 {
		t.Fatal("no release key, so no release can ever be installed")
	}
}

func TestVersionsCompareByNumber(t *testing.T) {
	for _, c := range []struct {
		a, b  string
		newer bool
	}{
		{"0.10.0", "0.9.0", true},
		{"1.0.0", "0.99.99", true},
		{"0.3.1", "0.3.0", true},
		{"0.3.0", "0.3.0", false},
		{"0.3.0", "0.3.1", false},
	} {
		a, okA := parseVersion(c.a)
		b, okB := parseVersion(c.b)
		if !okA || !okB {
			t.Fatalf("%s or %s did not parse", c.a, c.b)
		}
		if got := a.newerThan(b); got != c.newer {
			t.Errorf("%s newer than %s = %v", c.a, c.b, got)
		}
	}
}

// The real probe, on a real executable: everything above stands a file's content in
// for the version it prints.
func TestTheNewAgentIsActuallyRun(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in binary is a shell script")
	}
	publishScript := func(f *fixture, script string) {
		const name = "neverseen_0.4.0_linux_amd64.tar.gz"
		archive := tarGz(t, map[string]string{"neverseen": script})
		sums := sumsFor(name, archive)
		f.rel.tag = "v0.4.0"
		f.rel.files = map[string][]byte{name: archive, "checksums.txt": sums, "checksums.txt.sig": sign(f.key, sums)}
	}

	t.Run("it runs and is installed", func(t *testing.T) {
		f := newFixture(t, "0.3.0")
		f.updater.Probe = nil
		publishScript(f, "#!/bin/sh\necho 0.4.0\n")
		if tag, err := f.updater.Apply(t.Context()); err != nil || tag != "v0.4.0" {
			t.Fatalf("Apply = %q, %v", tag, err)
		}
	})
	t.Run("it exits non-zero and is not", func(t *testing.T) {
		f := newFixture(t, "0.3.0")
		f.updater.Probe = nil
		publishScript(f, "#!/bin/sh\necho 0.4.0\nexit 1\n")
		if tag, err := f.updater.Apply(t.Context()); err == nil {
			t.Fatalf("Apply = %q, nil; want an error", tag)
		}
		f.untouched(t)
	})
}
