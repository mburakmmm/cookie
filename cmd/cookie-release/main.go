// Command cookie-release packs, signs and verifies a Cookie Kernel release
// (M08, ARCHITECTURE.md §9: versioned image, config, changelog, ABI
// manifest, debug symbols, checksums and signature).
//
//	cookie-release keygen -out DIR
//	cookie-release pack   -build DIR -version V -channel C -commit H -source-date S
//	                      [-dirty] [-key FILE] -out DIR
//	cookie-release verify -pub FILE RELEASE(.tar | dir)
//
// A release is a directory (and a deterministic tar of it) holding the
// boot image, the kernel ELF with symbols, mkimage's provenance manifest,
// the build config, the syscall table, the changelog, SHA256SUMS and
// manifest.json; manifest.json.sig is an Ed25519 signature over the exact
// bytes of manifest.json. verify checks the signature against a public
// key it is given (never one shipped inside the release), then every
// listed file's size and SHA-256, and rejects missing or extra files.
// Output depends only on the inputs and -source-date (reproducible).
//
// The private key never enters the repository: keygen and pack refuse a
// key path inside the source tree.
package main

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const format = "cookie-kernel-release/1"

// File is one payload file of a release.
type File struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// Manifest is what the signature covers.
type Manifest struct {
	Format     string            `json:"format"`
	Name       string            `json:"name"`
	Version    string            `json:"version"`
	Channel    string            `json:"channel"`
	Arch       string            `json:"arch"`
	ABIProfile string            `json:"abi_profile"`
	Commit     string            `json:"commit"`
	Dirty      bool              `json:"dirty"`
	SourceDate string            `json:"source_date"`
	Toolchain  map[string]string `json:"toolchain"`
	Files      []File            `json:"files"`
}

var (
	semver   = regexp.MustCompile(`^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(-[0-9A-Za-z.-]+)?$`)
	channels = map[string]bool{"nightly": true, "testing": true, "stable": true}
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	var err error
	switch os.Args[1] {
	case "pack":
		err = cmdPack(os.Args[2:])
	case "verify":
		err = cmdVerify(os.Args[2:])
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "cookie-release:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: cookie-release pack|verify (see the package doc)")
	os.Exit(2)
}

// ---------------------------------------------------------------- keys

// insideTree reports whether path lies in the source tree rooted at the
// nearest go.mod above the working directory.
func insideTree(path string) (bool, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return false, err
	}
	wd, err := os.Getwd()
	if err != nil {
		return false, err
	}
	for d := wd; ; d = filepath.Dir(d) {
		if _, err := os.Stat(filepath.Join(d, "go.mod")); err == nil {
			rel, err := filepath.Rel(d, abs)
			return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)), nil
		}
		if filepath.Dir(d) == d {
			return false, nil
		}
	}
}

// ---------------------------------------------------------------- pack

// syscallTable lists the syscall numbers the dispatcher handles (the case
// labels of Kernel.syscallNr in kernel/linux/syscall.go and of syscallArch,
// the older calls that only one architecture has; valued from the
// package's integer constants). Being dispatched
// is not being fully implemented: LINUX_ABI.md and the milestone ABI
// tables say how far each one goes.
func syscallTable(src, arch string) ([]map[string]any, error) {
	fset := token.NewFileSet()
	// The nr* constants are spread over the package's files.
	others, err := filepath.Glob(filepath.Join(filepath.Dir(src), "*.go"))
	if err != nil {
		return nil, err
	}
	var decls []ast.Decl
	for _, o := range others {
		foreign := map[string]string{"arm64": "_amd64.go", "amd64": "_arm64.go"}[arch]
		if strings.HasSuffix(o, "_test.go") || strings.HasSuffix(o, foreign) {
			continue
		}
		g, err := parser.ParseFile(fset, o, nil, 0)
		if err != nil {
			return nil, err
		}
		decls = append(decls, g.Decls...)
	}
	vals := map[string]int64{}
	for _, d := range decls {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok != token.CONST {
			continue
		}
		for _, s := range g.Specs {
			vs := s.(*ast.ValueSpec)
			for i, n := range vs.Names {
				if i >= len(vs.Values) {
					continue
				}
				if lit, ok := vs.Values[i].(*ast.BasicLit); ok && lit.Kind == token.INT && strings.HasPrefix(n.Name, "nr") {
					v, err := strconv.ParseInt(lit.Value, 0, 64)
					if err == nil {
						vals[n.Name] = v
					}
				}
			}
		}
	}
	seen := map[string]bool{}
	for _, d := range decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Recv == nil || fn.Name.Name != "syscallNr" && fn.Name.Name != "syscallArch" {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if cc, ok := n.(*ast.CaseClause); ok {
				for _, e := range cc.List {
					if id, ok := e.(*ast.Ident); ok && strings.HasPrefix(id.Name, "nr") {
						seen[id.Name] = true
					}
				}
			}
			return true
		})
	}
	if len(seen) == 0 {
		return nil, fmt.Errorf("%s: no dispatcher cases found", src)
	}
	var out []map[string]any
	for name := range seen {
		v, ok := vals[name]
		if !ok {
			return nil, fmt.Errorf("%s: %s has no constant value", src, name)
		}
		out = append(out, map[string]any{"nr": v, "id": name})
	}
	sort.Slice(out, func(i, j int) bool { return out[i]["nr"].(int64) < out[j]["nr"].(int64) })
	return out, nil
}

func readToolchain(path string) (map[string]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	m := map[string]string{}
	for _, l := range strings.Split(string(b), "\n") {
		if l = strings.TrimSpace(l); l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		if k, v, ok := strings.Cut(l, "="); ok {
			m[k] = v
		}
	}
	return m, nil
}

type payload struct {
	name string
	data []byte
}

func cmdPack(args []string) error {
	fs := flag.NewFlagSet("pack", flag.ExitOnError)
	build := fs.String("build", "build", "build directory (cookie-m00.img, kernel-m00.elf, cookie-m00.manifest.json)")
	root := fs.String("root", ".", "source tree (toolchain.lock, CHANGELOG.md, kernel/linux/syscall.go)")
	version := fs.String("version", "", "SemVer of the kernel")
	channel := fs.String("channel", "nightly", "nightly | testing | stable")
	commit := fs.String("commit", "", "source commit (40 hex)")
	dirty := fs.Bool("dirty", false, "the source tree had uncommitted changes")
	date := fs.Int64("source-date", -1, "commit time (unix seconds): every timestamp in the release")
	key := fs.String("key", "", "ssh-keygen -Y sign key file (a FIDO2 ed25519-sk handle for testing/stable; outside the source tree); none: unsigned nightly")
	out := fs.String("out", "", "output directory (created; must not exist)")
	fs.Parse(args)
	m, files, err := pack(*build, *root, *version, *channel, *commit, *dirty, *date)
	if err != nil {
		return err
	}
	if *key == "" && *channel != "nightly" {
		return fmt.Errorf("pack: a %s release must be signed (-key)", *channel)
	}
	if *dirty && *channel != "nightly" {
		return fmt.Errorf("pack: a %s release cannot come from a dirty tree", *channel)
	}
	var signer func([]byte) ([]byte, error)
	if *key != "" {
		if signer, err = sshSigner(*key, *channel); err != nil {
			return err
		}
	}
	return write(*out, m, files, signer, *date)
}

// sshSigner signs with "ssh-keygen -Y sign" (the key, for a FIDO2 key a
// handle, stays where it is; the authenticator asks for a touch) and checks
// the result against the key's .pub before the release is written.
func sshSigner(key, channel string) (func([]byte) ([]byte, error), error) {
	if in, err := insideTree(key); err != nil || in {
		return nil, fmt.Errorf("%s is inside the source tree: refusing a signing key there", key)
	}
	pb, err := os.ReadFile(key + ".pub")
	if err != nil {
		return nil, err
	}
	pub, err := parseAuthorizedKey(pb)
	if err != nil {
		return nil, fmt.Errorf("%s.pub: %v", key, err)
	}
	if channel != "nightly" && !pub.hardware() {
		return nil, fmt.Errorf("a %s release must be signed with a hardware key (%s or %s), not %s", channel, typeSKEd, typeSKEC, pub.typ)
	}
	return func(manifest []byte) ([]byte, error) {
		tool := os.Getenv("SSH_KEYGEN") // e.g. Homebrew's OpenSSH, built with libfido2
		if tool == "" {
			tool = "ssh-keygen"
		}
		cmd := exec.Command(tool, "-q", "-Y", "sign", "-n", sigNamespace, "-f", key)
		cmd.Stdin = bytes.NewReader(manifest)
		cmd.Stderr = os.Stderr // touch / PIN prompts
		sig, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("ssh-keygen -Y sign: %v", err)
		}
		if _, err := checkSig(sig, manifest, pub, channel); err != nil {
			return nil, fmt.Errorf("the new signature does not verify: %v", err)
		}
		return sig, nil
	}, nil
}

// checkSig verifies the signature and the channel's key policy: testing
// and stable need a hardware key and a touch (user presence).
func checkSig(sig, manifest []byte, pub *sshPub, channel string) (*sshSig, error) {
	s, err := verifySSHSig(sig, manifest, pub)
	if err != nil {
		return nil, err
	}
	if channel != "nightly" && (!pub.hardware() || s.flags&skUserPresent == 0) {
		return nil, fmt.Errorf("a %s release needs a hardware-key signature made with user presence", channel)
	}
	return s, nil
}

func pack(build, root, version, channel, commit string, dirty bool, date int64) (*Manifest, []payload, error) {
	if !semver.MatchString(version) {
		return nil, nil, fmt.Errorf("pack: version %q is not SemVer", version)
	}
	if !channels[channel] {
		return nil, nil, fmt.Errorf("pack: channel %q (nightly, testing, stable)", channel)
	}
	if channel == "stable" && strings.Contains(version, "-") {
		return nil, nil, fmt.Errorf("pack: stable cannot carry a pre-release version %q", version)
	}
	if len(commit) != 40 || strings.Trim(commit, "0123456789abcdef") != "" {
		return nil, nil, fmt.Errorf("pack: commit %q is not a full hex hash", commit)
	}
	if date < 0 {
		return nil, nil, errors.New("pack: -source-date required")
	}
	read := func(dir, name string) ([]byte, error) { return os.ReadFile(filepath.Join(dir, name)) }
	img, err := read(build, "cookie-m00.img")
	if err != nil {
		return nil, nil, err
	}
	elf, err := read(build, "kernel-m00.elf")
	if err != nil {
		return nil, nil, err
	}
	prov, err := read(build, "cookie-m00.manifest.json")
	if err != nil {
		return nil, nil, err
	}
	var pm struct {
		ImageSHA256  string            `json:"image_sha256"`
		KernelSHA256 string            `json:"kernel_elf_sha256"`
		GoVersion    string            `json:"go_version"`
		Unmodified   bool              `json:"go_elf_bytes_unmodified"`
		Settings     map[string]string `json:"build_settings"`
	}
	if err := json.Unmarshal(prov, &pm); err != nil {
		return nil, nil, fmt.Errorf("pack: provenance manifest: %v", err)
	}
	if pm.ImageSHA256 != hexSum(img) || pm.KernelSHA256 != hexSum(elf) || !pm.Unmodified {
		return nil, nil, errors.New("pack: the image or ELF does not match mkimage's provenance manifest")
	}
	arch := pm.Settings["GOARCH"]
	if arch != "arm64" && arch != "amd64" {
		return nil, nil, fmt.Errorf("pack: the kernel was built for architecture %q", arch)
	}
	// scripts/build.sh links the commit and VERSION into the kernel (-X):
	// the build must be of this source.
	if !bytes.Contains(elf, []byte(commit)) || !bytes.Contains(elf, []byte(version)) {
		return nil, nil, fmt.Errorf("pack: the kernel ELF was not built from commit %.12s / version %s (rebuild)", commit, version)
	}
	tc, err := readToolchain(filepath.Join(root, "toolchain.lock"))
	if err != nil {
		return nil, nil, err
	}
	if tc["GO_VERSION"] != pm.GoVersion {
		return nil, nil, fmt.Errorf("pack: built with %s, toolchain.lock pins %s", pm.GoVersion, tc["GO_VERSION"])
	}
	tc["GOARCH"] = arch // (the file names the default)
	sys, err := syscallTable(filepath.Join(root, "kernel/linux/syscall.go"), arch)
	if err != nil {
		return nil, nil, err
	}
	abi, _ := json.MarshalIndent(map[string]any{
		"abi_profile": "linux-6.12-" + arch,
		"note":        "syscall numbers routed by the dispatcher; their semantics and limits are in LINUX_ABI.md and docs/*/ABI_STATUS.md",
		"syscalls":    sys,
	}, "", "  ")
	cl, err := read(root, "CHANGELOG.md")
	if err != nil {
		return nil, nil, err
	}
	if !bytes.Contains(cl, []byte("## "+version)) {
		return nil, nil, fmt.Errorf("pack: CHANGELOG.md has no \"## %s\" section", version)
	}
	var cfg bytes.Buffer
	fmt.Fprintf(&cfg, "# Cookie Kernel %s build configuration\n", version)
	keys := make([]string, 0, len(tc))
	for k := range tc {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(&cfg, "%s=%s\n", k, tc[k])
	}
	fmt.Fprintf(&cfg, "COMMIT=%s\nDIRTY=%v\n", commit, dirty)
	license, err1 := read(root, "LICENSE")
	notice, err2 := read(root, "NOTICE")
	goLicense, err3 := read(build, "LICENSE.go") // of the runtime and library in the image
	if err := errors.Join(err1, err2, err3); err != nil {
		return nil, nil, err
	}
	files := []payload{
		{"Image", img},
		{"kernel.elf", elf},
		{"provenance.json", prov},
		{"config.txt", cfg.Bytes()},
		{"abi.json", append(abi, '\n')},
		{"CHANGELOG.md", cl},
		{"LICENSE", license},
		{"LICENSE.go", goLicense},
		{"NOTICE", notice},
	}
	m := &Manifest{
		Format: format, Name: "cookie-kernel", Version: version, Channel: channel, Arch: arch,
		ABIProfile: "linux-6.12-" + arch, Commit: commit, Dirty: dirty,
		SourceDate: time.Unix(date, 0).UTC().Format(time.RFC3339),
		Toolchain:  map[string]string{"go": tc["GO_VERSION"], "go_archive_sha256": tc["GO_ARCHIVE_SHA256"], "goos": tc["GOOS"], "goarch": tc["GOARCH"], "cgo": tc["CGO_ENABLED"]},
	}
	var sums bytes.Buffer
	for _, f := range files {
		m.Files = append(m.Files, File{Name: f.name, Size: int64(len(f.data)), SHA256: hexSum(f.data)})
		fmt.Fprintf(&sums, "%s  %s\n", hexSum(f.data), f.name)
	}
	files = append(files, payload{"SHA256SUMS", sums.Bytes()})
	m.Files = append(m.Files, File{Name: "SHA256SUMS", Size: int64(sums.Len()), SHA256: hexSum(sums.Bytes())})
	return m, files, nil
}

func hexSum(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

func encodeManifest(m *Manifest) []byte {
	b, _ := json.MarshalIndent(m, "", "  ")
	return append(b, '\n')
}

func write(out string, m *Manifest, files []payload, signer func([]byte) ([]byte, error), date int64) error {
	if out == "" {
		return errors.New("pack: -out required")
	}
	if _, err := os.Stat(out); err == nil {
		return fmt.Errorf("pack: %s exists", out)
	}
	mb := encodeManifest(m)
	all := append(files, payload{"manifest.json", mb})
	if signer != nil {
		sig, err := signer(mb)
		if err != nil {
			return err
		}
		all = append(all, payload{"manifest.json.sig", sig})
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	base := fmt.Sprintf("cookie-kernel-%s-%s", m.Version, m.Arch)
	var tb bytes.Buffer
	tw := tar.NewWriter(&tb)
	mt := time.Unix(date, 0).UTC()
	for _, f := range all {
		if err := os.WriteFile(filepath.Join(out, f.name), f.data, 0o644); err != nil {
			return err
		}
		h := &tar.Header{Name: base + "/" + f.name, Mode: 0o644, Size: int64(len(f.data)), ModTime: mt, Format: tar.FormatPAX, Uname: "root", Gname: "root"}
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		tw.Write(f.data)
	}
	if err := tw.Close(); err != nil {
		return err
	}
	tp := filepath.Join(filepath.Dir(filepath.Clean(out)), base+".tar")
	if err := os.WriteFile(tp, tb.Bytes(), 0o644); err != nil {
		return err
	}
	fmt.Printf("%s %s (%s) signed=%v\n%s  %s\n", m.Name, m.Version, m.Channel, signer != nil, hexSum(tb.Bytes()), filepath.Base(tp))
	return nil
}

// ---------------------------------------------------------------- verify

func cmdVerify(args []string) error {
	fs := flag.NewFlagSet("verify", flag.ExitOnError)
	pubPath := fs.String("pub", "", "trusted OpenSSH public key (not from the release)")
	fs.Parse(args)
	if *pubPath == "" || fs.NArg() != 1 {
		return errors.New("verify: -pub KEY RELEASE")
	}
	pb, err := os.ReadFile(*pubPath)
	if err != nil {
		return err
	}
	pub, err := parseAuthorizedKey(pb)
	if err != nil {
		return err
	}
	files, err := load(fs.Arg(0))
	if err != nil {
		return err
	}
	m, s, err := verify(files, pub)
	if err != nil {
		return err
	}
	how := "software key"
	if pub.hardware() {
		how = fmt.Sprintf("hardware key, flags=%#x counter=%d", s.flags, s.count)
	}
	fmt.Printf("OK %s %s (%s) commit %s, %d files, %s %s\n", m.Name, m.Version, m.Channel, m.Commit[:12], len(m.Files), pub.fingerprint(), how)
	return nil
}

// load reads a release directory or tar into name -> bytes.
func load(path string) (map[string][]byte, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	files := map[string][]byte{}
	if st.IsDir() {
		ents, err := os.ReadDir(path)
		if err != nil {
			return nil, err
		}
		for _, e := range ents {
			if !e.Type().IsRegular() {
				return nil, fmt.Errorf("verify: %s is not a regular file", e.Name())
			}
			b, err := os.ReadFile(filepath.Join(path, e.Name()))
			if err != nil {
				return nil, err
			}
			files[e.Name()] = b
		}
		return files, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	tr := tar.NewReader(f)
	prefix := ""
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		dir, name := filepath.Split(filepath.Clean(h.Name))
		if h.Typeflag != tar.TypeReg || strings.Count(h.Name, "/") != 1 || name == "" {
			return nil, fmt.Errorf("verify: unexpected tar entry %q", h.Name)
		}
		if prefix == "" {
			prefix = dir
		} else if dir != prefix {
			return nil, fmt.Errorf("verify: entry %q outside %s", h.Name, prefix)
		}
		if _, dup := files[name]; dup {
			return nil, fmt.Errorf("verify: duplicate entry %q", name)
		}
		b, err := io.ReadAll(io.LimitReader(tr, 1<<30))
		if err != nil {
			return nil, err
		}
		files[name] = b
	}
	return files, nil
}

func verify(files map[string][]byte, pub *sshPub) (*Manifest, *sshSig, error) {
	mb, ok := files["manifest.json"]
	if !ok {
		return nil, nil, errors.New("verify: no manifest.json")
	}
	sb, ok := files["manifest.json.sig"]
	if !ok {
		return nil, nil, errors.New("verify: unsigned release (no manifest.json.sig)")
	}
	sig, err := verifySSHSig(sb, mb, pub)
	if err != nil {
		return nil, nil, fmt.Errorf("verify: %v", err)
	}
	var m Manifest
	dec := json.NewDecoder(bytes.NewReader(mb))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return nil, nil, fmt.Errorf("verify: manifest: %v", err)
	}
	if m.Format != format {
		return nil, nil, fmt.Errorf("verify: format %q", m.Format)
	}
	want := map[string]bool{"manifest.json": true, "manifest.json.sig": true}
	for _, f := range m.Files {
		b, ok := files[f.Name]
		if !ok {
			return nil, nil, fmt.Errorf("verify: %s missing", f.Name)
		}
		if int64(len(b)) != f.Size || hexSum(b) != f.SHA256 {
			return nil, nil, fmt.Errorf("verify: %s: checksum mismatch", f.Name)
		}
		want[f.Name] = true
	}
	for name := range files {
		if !want[name] {
			return nil, nil, fmt.Errorf("verify: %s is not in the manifest", name)
		}
	}
	// The channel is signed: its key policy holds for every copy.
	if _, err := checkSig(sb, mb, pub, m.Channel); err != nil {
		return nil, nil, fmt.Errorf("verify: %v", err)
	}
	return &m, sig, nil
}
