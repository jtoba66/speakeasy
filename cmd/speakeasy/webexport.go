package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Static hosts such as Cloudflare Pages cap each file at 25 MiB.
const staticFileLimit = 25 << 20

// staticHeaders is Cloudflare Pages' _headers: the same security headers
// `speakeasy web` sends, revalidation for the app files, and a day of
// caching for the proving keys (their digests are checked on chain).
// no-transform stops the CDN from changing what it serves, such as adding
// its analytics script to the page, so visitors get the files in the
// release's SHA256SUMS. The keys rule drops the first Cache-Control so the
// two do not merge into "no-cache, public, ...".
const staticHeaders = `/*
  Content-Security-Policy: %s
  X-Frame-Options: DENY
  Referrer-Policy: no-referrer
  X-Content-Type-Options: nosniff
  Cache-Control: no-cache, no-transform
/keys/*
  ! Cache-Control
  Cache-Control: public, max-age=86400, no-transform
`

// exportSite writes the app as plain files for a static host: the web
// files, config.json, the proving keys the browser needs, the prover, and
// _headers. The prover and any key over the size limit are split into
// parts (reassembled and hash-checked by worker.js). The ceremony page is
// left out: it belongs to a coordinator, not the app.
func exportSite(webDir, out, keysDir string, cfg webConfig, connectSrc string) error {
	if _, err := os.Stat(out); err == nil {
		return fmt.Errorf("%s exists; remove it first", out)
	}
	if err := os.MkdirAll(filepath.Join(out, "keys"), 0o755); err != nil {
		return err
	}
	err := filepath.WalkDir(webDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(webDir, p)
		base := d.Name()
		if rel != "." && strings.HasPrefix(base, ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(out, rel), 0o755)
		}
		if base == "speakeasy.wasm" || strings.HasPrefix(base, "ceremony.") || strings.HasPrefix(base, "admin.") {
			return nil
		}
		return copyFile(p, filepath.Join(out, rel))
	})
	if err != nil {
		return err
	}
	b, _ := json.MarshalIndent(cfg, "", "  ")
	if err := os.WriteFile(filepath.Join(out, "config.json"), b, 0o644); err != nil {
		return err
	}
	circuits := []string{"transact"}
	if cfg.Pool != "" || len(cfg.Pools) > 0 {
		circuits = append(circuits, "withdraw")
	}
	for _, c := range circuits {
		for _, ext := range []string{"r1cs", "pk", "vk"} {
			f := c + "." + ext
			b, err := os.ReadFile(filepath.Join(keysDir, f))
			if err != nil {
				return err
			}
			if err := writeParts(out, "keys/"+f, b, len(b) > staticFileLimit); err != nil {
				return err
			}
		}
	}
	wasm, err := os.ReadFile(filepath.Join(webDir, "speakeasy.wasm"))
	if err != nil {
		return err
	}
	if err := writeParts(out, "speakeasy.wasm", wasm, true); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(out, "_headers"), []byte(fmt.Sprintf(staticHeaders, csp(connectSrc))), 0o644); err != nil {
		return err
	}
	// Every file must fit the host's limit.
	err = filepath.WalkDir(out, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if st, err := d.Info(); err == nil && st.Size() > staticFileLimit {
			return fmt.Errorf("%s is %d bytes, over the 25 MiB static host limit", p, st.Size())
		}
		return nil
	})
	if err != nil {
		return err
	}
	return writeSums(out)
}

// writeSums writes SHA256SUMS (the format sha256sum -c reads) for every
// file in the site, so anyone can check a hosted copy against a release.
// The Go version is recorded because the prover is only byte-identical
// when rebuilt with the same one.
func writeSums(out string) error {
	if err := os.WriteFile(filepath.Join(out, "build.txt"), []byte("go "+runtime.Version()+"\n"), 0o644); err != nil {
		return err
	}
	var b strings.Builder
	err := filepath.WalkDir(out, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(out, p)
		rel = filepath.ToSlash(rel)
		if rel == "SHA256SUMS" {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		fmt.Fprintf(&b, "%s  %s\n", hex.EncodeToString(sum[:]), rel)
		return nil
	})
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(out, "SHA256SUMS"), []byte(b.String()), 0o644)
}

// writeParts writes data at name, or, when split is set, as name.0,
// name.1, ... under the size limit, plus name.json ({files, sha256}) either
// way, which worker.js reads to fetch the file, reassemble it and check the
// hash.
func writeParts(out, name string, data []byte, split bool) error {
	const part = 20 << 20
	var files []string
	if !split {
		if err := os.WriteFile(filepath.Join(out, name), data, 0o644); err != nil {
			return err
		}
		files = []string{name}
	}
	for i := 0; split && i*part < len(data); i++ {
		p := fmt.Sprintf("%s.%d", name, i)
		end := min((i+1)*part, len(data))
		if err := os.WriteFile(filepath.Join(out, p), data[i*part:end], 0o644); err != nil {
			return err
		}
		files = append(files, p)
	}
	sum := sha256.Sum256(data)
	m, _ := json.Marshal(map[string]any{"files": files, "sha256": hex.EncodeToString(sum[:])})
	return os.WriteFile(filepath.Join(out, name+".json"), m, 0o644)
}

func copyFile(src, dst string) error {
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return os.WriteFile(dst, b, 0o644)
}
