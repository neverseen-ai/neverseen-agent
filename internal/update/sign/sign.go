//go:build ignore

// The release key's two uses, run on the maintainer's machine and nowhere else:
//
//	go run ./internal/update/sign/sign.go generate KEYFILE
//	go run ./internal/update/sign/sign.go sign KEYFILE checksums.txt
//
// generate writes a new private key to KEYFILE (0600, refusing to overwrite one) and
// prints the public half, which goes into internal/update/key.go. sign writes
// checksums.txt.sig beside the file it is given; uploaded to the release, it is what
// lets installed agents take that release.
//
// Not part of the agent, and deliberately not a subcommand of it: a binary on every
// workstation has no business knowing how to sign a release, and the CI has no
// business holding the key — a release published by whoever controls the
// repository is exactly what the signature is there to refuse.
//
// TODO: the key file is the bare seed, protected by its permissions alone. The
// upgrade is a key held in a hardware token, with this tool asking it to sign.
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"os"
	"strings"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "sign:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	switch {
	case len(args) == 2 && args[0] == "generate":
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return err
		}
		// O_EXCL: overwriting the key would strand every installed agent on the
		// release it has, with nothing able to sign the next one for it.
		f, err := os.OpenFile(args[1], os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintln(f, base64.StdEncoding.EncodeToString(priv.Seed())); err != nil {
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
		fmt.Println(base64.StdEncoding.EncodeToString(pub))
		return nil

	case len(args) == 3 && args[0] == "sign":
		raw, err := os.ReadFile(args[1])
		if err != nil {
			return err
		}
		seed, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
		if err != nil || len(seed) != ed25519.SeedSize {
			return fmt.Errorf("%s is not a release key", args[1])
		}
		message, err := os.ReadFile(args[2])
		if err != nil {
			return err
		}
		sig := ed25519.Sign(ed25519.NewKeyFromSeed(seed), message)
		out := args[2] + ".sig"
		if err := os.WriteFile(out, []byte(base64.StdEncoding.EncodeToString(sig)+"\n"), 0o644); err != nil {
			return err
		}
		fmt.Println("wrote", out)
		return nil

	default:
		return fmt.Errorf("usage: sign.go generate KEYFILE | sign KEYFILE checksums.txt")
	}
}
