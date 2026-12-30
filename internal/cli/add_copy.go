package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/govex-go/govex/internal/modfile"
)

const addCopyUsage = "usage: govex add cp <source> [--out <dir>] [--as <alias>] [--force] [--allow-insecure-http] [dir]"

// AddCopyOptions configures `govex add cp` / `govex add copy`.
type AddCopyOptions struct {
	Source            string
	OutDir            string
	Alias             string
	ProjectDir        string
	Force             bool
	AllowInsecureHTTP bool
}

func parseAddCopyArgs(args []string) (AddCopyOptions, error) {
	opts := AddCopyOptions{ProjectDir: "."}
	hasDir := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--out" || arg == "-o":
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
				return opts, fmt.Errorf("govex add cp: %s requires an output directory\n%s", arg, addCopyUsage)
			}
			i++
			opts.OutDir = args[i]
		case strings.HasPrefix(arg, "--out="):
			opts.OutDir = strings.TrimPrefix(arg, "--out=")
		case strings.HasPrefix(arg, "-o="):
			opts.OutDir = strings.TrimPrefix(arg, "-o=")
		case arg == "--as":
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
				return opts, fmt.Errorf("govex add cp: --as requires an alias name\n%s", addCopyUsage)
			}
			i++
			opts.Alias = args[i]
		case strings.HasPrefix(arg, "--as="):
			opts.Alias = strings.TrimPrefix(arg, "--as=")
		case arg == "--force" || arg == "-f":
			opts.Force = true
		case arg == "--allow-insecure-http":
			opts.AllowInsecureHTTP = true
		case strings.HasPrefix(arg, "-"):
			return opts, fmt.Errorf("govex add cp: unknown flag %q\n%s", arg, addCopyUsage)
		default:
			if opts.Source == "" {
				opts.Source = arg
			} else if !hasDir {
				opts.ProjectDir = arg
				hasDir = true
			} else {
				return opts, fmt.Errorf("govex add cp: unexpected extra argument %q\n%s", arg, addCopyUsage)
			}
		}
	}
	if strings.TrimSpace(opts.Source) == "" {
		return opts, fmt.Errorf("%s", addCopyUsage)
	}
	return opts, nil
}

// RunAddCopy implements `govex add cp` / `govex add copy`: copies a local or remote
// `.gox` file or directory directly into `[dir]/[--out]`, aligns `mod <alias>` declarations,
// and configures `_mod.gox` (`_mods.gox`) automatically.
func RunAddCopy(args []string) error {
	opts, err := parseAddCopyArgs(args)
	if err != nil {
		return err
	}

	absProj, err := filepath.Abs(opts.ProjectDir)
	if err != nil {
		return err
	}
	info, err := os.Stat(absProj)
	if err != nil || !info.IsDir() {
		return fmt.Errorf("project directory %q not found", opts.ProjectDir)
	}

	unlock, err := lockPackages(absProj)
	if err != nil {
		return err
	}
	defer unlock()

	modFileName, mf, err := ensureProjectModFile(absProj)
	if err != nil {
		return err
	}

	srcAbs, srcIsDir, cleanupSrc, err := resolveCopySource(absProj, mf, opts.Source, opts.AllowInsecureHTTP)
	if err != nil {
		return err
	}
	if cleanupSrc != nil {
		defer cleanupSrc()
	}

	destDirAbs, destRelSlash, err := resolveCopyDestDir(absProj, mf, opts.OutDir, srcAbs, srcIsDir)
	if err != nil {
		return err
	}

	alias, modTargetName, aliasTargetPath, needsUpsert, err := resolveCopyAliasAndMod(absProj, mf, destDirAbs, destRelSlash, opts.Alias)
	if err != nil {
		return err
	}

	copiedFiles, err := stageAndCopyFiles(srcAbs, srcIsDir, destDirAbs, modTargetName, opts.Force)
	if err != nil {
		return err
	}

	if needsUpsert {
		modPath := filepath.Join(absProj, modFileName)
		if err := upsertModAlias(modPath, alias, aliasTargetPath); err != nil {
			return err
		}
	}

	// Verify the updated _mod.gox / _mods.gox parses cleanly.
	if _, err := loadRawModFile(absProj); err != nil {
		return fmt.Errorf("validate %s after copy: %w", modFileName, err)
	}

	displayOut := "./" + destRelSlash
	if destRelSlash == "." {
		displayOut = "."
	}
	fmt.Printf("  %s Copied %d file(s) -> %s (%s: %s)\n",
		Green("✓"), len(copiedFiles), Bold(displayOut), modFileName, Bold(alias))
	return nil
}

func ensureProjectModFile(absProj string) (string, *modfile.ModFile, error) {
	if hasModFile(absProj) {
		mf, err := loadRawModFile(absProj)
		if err != nil {
			return "", nil, err
		}
		return mf.FileName, mf, nil
	}
	// If the project has _app.gox or core/App.gox or go.mod, bootstrap _mod.gox cleanly.
	hasApp := false
	for _, marker := range []string{"_app.gox", filepath.Join("core", "App.gox"), "go.mod"} {
		if _, err := os.Stat(filepath.Join(absProj, marker)); err == nil {
			hasApp = true
			break
		}
	}
	if !hasApp {
		return "", nil, fmt.Errorf("no _mod.gox found in %s (run inside a GoVex project)", absProj)
	}
	modPath := filepath.Join(absProj, modfile.FileName)
	initial := "// _mod.gox\nmap {\n}\n"
	if _, err := os.Stat(filepath.Join(absProj, "_app.gox")); err == nil {
		initial = "// _mod.gox\nmap {\n    root -> \"./_app.gox\"\n}\n"
	} else if _, err := os.Stat(filepath.Join(absProj, "core", "App.gox")); err == nil {
		initial = "// _mod.gox\nmap {\n    root -> \"./core/App.gox\"\n}\n"
	}
	if err := os.WriteFile(modPath, []byte(initial), 0o644); err != nil {
		return "", nil, err
	}
	mf, err := loadRawModFile(absProj)
	if err != nil {
		return "", nil, err
	}
	return mf.FileName, mf, nil
}

func resolveCopySource(
	absProj string,
	rootMF *modfile.ModFile,
	rawSource string,
	allowInsecureHTTP bool,
) (srcAbs string, isDir bool, cleanup func(), err error) {
	raw := strings.TrimSpace(rawSource)
	if raw == "" {
		return "", false, nil, fmt.Errorf("empty copy source")
	}

	// 1. Local filesystem path (checked relative to current working directory first, then absProj).
	for _, candidate := range localSourceCandidates(absProj, raw) {
		if _, statErr := os.Stat(candidate); statErr == nil {
			realSrc, evalErr := filepath.EvalSymlinks(candidate)
			if evalErr != nil {
				realSrc = candidate
			}
			realInfo, statErr := os.Stat(realSrc)
			if statErr != nil {
				return "", false, nil, statErr
			}
			if !realInfo.IsDir() && !isCopyableSingleFile(realSrc) {
				return "", false, nil, fmt.Errorf("source file %q must be a .gox, .go, or .css file", raw)
			}
			return realSrc, realInfo.IsDir(), nil, nil
		}
	}

	// If it explicitly starts with ./, ../, /, or ~, do not fall back to remote URL parsing.
	if isExplicitLocalPath(raw) {
		return "", false, nil, fmt.Errorf("local source %q not found", raw)
	}

	// 2. Installed alias subpath inside current project (e.g. `vexui//components/feedback/Toaster.gox`)
	// when the alias is already mapped in _mod.gox and no `@version` suffix was requested.
	baseSpec, subpath, hasSub := strings.Cut(raw, "//")
	if hasSub && !strings.Contains(raw, "@") && rootMF != nil {
		if aliasTarget, ok := rootMF.Aliases[baseSpec]; ok {
			cleanSub, subErr := validateSubpath(subpath)
			if subErr != nil {
				return "", false, nil, subErr
			}
			aliasAbs := filepath.Clean(filepath.Join(absProj, filepath.FromSlash(aliasTarget)))
			joined, joinErr := safeJoin(aliasAbs, cleanSub)
			if joinErr == nil {
				if info, statErr := os.Stat(joined); statErr == nil {
					return joined, info.IsDir(), nil, nil
				}
			}
		}
	}

	// 3. Remote registry short name or repository / archive URL (with optional `//subpath` and `@version`).
	// Note: for `govex add cp`, `//subpath` may point to EITHER a directory OR a single `.gox` file!
	resolvedSpec, err := resolveCopyRemoteSpec(raw)
	if err != nil {
		return "", false, nil, err
	}
	pt, err := parsePackageTargetWithOptions(resolvedSpec, allowInsecureHTTP)
	if err != nil {
		return "", false, nil, fmt.Errorf("source %q not found locally and is not a valid package URL: %w", raw, err)
	}

	// Fetch the repository root into a temporary directory so both directory and single-file subpaths work.
	requestedSubpath := pt.Subpath
	pt.Subpath = ""

	if err := os.MkdirAll(filepath.Join(absProj, ".gox"), 0o755); err != nil {
		return "", false, nil, err
	}
	tmpDir, err := os.MkdirTemp(filepath.Join(absProj, ".gox"), "tmp-cp-*")
	if err != nil {
		return "", false, nil, err
	}
	cleanupFn := func() { _ = os.RemoveAll(tmpDir) }

	if _, _, err := fetchPackageToDir(pt, tmpDir); err != nil {
		cleanupFn()
		return "", false, nil, err
	}

	targetAbs := tmpDir
	if requestedSubpath != "" {
		cleanSub, err := validateSubpath(requestedSubpath)
		if err != nil {
			cleanupFn()
			return "", false, nil, err
		}
		joined, err := safeJoin(tmpDir, cleanSub)
		if err != nil {
			cleanupFn()
			return "", false, nil, err
		}
		realBase, err := filepath.EvalSymlinks(tmpDir)
		if err != nil {
			cleanupFn()
			return "", false, nil, err
		}
		realTarget, err := filepath.EvalSymlinks(joined)
		if err != nil {
			cleanupFn()
			return "", false, nil, fmt.Errorf("subpath %q not found in %s", requestedSubpath, pt.Source)
		}
		rel, err := filepath.Rel(realBase, realTarget)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
			cleanupFn()
			return "", false, nil, fmt.Errorf("subpath %q escapes package root", requestedSubpath)
		}
		targetAbs = realTarget
	} else {
		// Only prune .goxignore when copying the whole repo root; when an author
		// explicitly asks for `repo//examples/Card.gox`, let them copy it.
		if err := pruneGoxIgnored(tmpDir); err != nil {
			cleanupFn()
			return "", false, nil, err
		}
	}

	tInfo, err := os.Stat(targetAbs)
	if err != nil {
		cleanupFn()
		return "", false, nil, err
	}
	if !tInfo.IsDir() && !isCopyableSingleFile(targetAbs) {
		cleanupFn()
		return "", false, nil, fmt.Errorf("remote subpath %q must be a directory or a .gox/.go/.css file", requestedSubpath)
	}
	return targetAbs, tInfo.IsDir(), cleanupFn, nil
}

// resolveCopyRemoteSpec expands `<registry-short-name>//<subpath>[@version]` as well as `<registry-short-name>[@version]`.
func resolveCopyRemoteSpec(raw string) (string, error) {
	if base, rest, hasSub := strings.Cut(raw, "//"); hasSub && !strings.ContainsAny(base, "/:\\") {
		subpath, ver := splitVersionSuffix("//" + rest)
		subpath = strings.TrimPrefix(subpath, "//")
		shortQuery := base
		if ver != "" {
			shortQuery += "@" + ver
		}
		resolvedRepo, wasShort, err := resolveRegistryTarget(shortQuery)
		if err != nil {
			return "", err
		}
		if wasShort {
			repoBase, repoVer := splitVersionSuffix(resolvedRepo)
			out := strings.TrimRight(repoBase, "/") + "//" + subpath
			if repoVer != "" {
				out += "@" + repoVer
			}
			return out, nil
		}
	}
	resolved, _, err := resolveRegistryTarget(raw)
	return resolved, err
}

func localSourceCandidates(absProj, raw string) []string {
	if filepath.IsAbs(raw) {
		return []string{filepath.Clean(raw)}
	}
	var out []string
	if absCwd, err := filepath.Abs(raw); err == nil {
		out = append(out, absCwd)
	}
	inProj := filepath.Clean(filepath.Join(absProj, raw))
	if len(out) == 0 || out[0] != inProj {
		out = append(out, inProj)
	}
	return out
}

func isExplicitLocalPath(raw string) bool {
	if filepath.IsAbs(raw) || strings.HasPrefix(raw, "./") || strings.HasPrefix(raw, "../") ||
		strings.HasPrefix(raw, `.\`) || strings.HasPrefix(raw, `..\`) || raw == "." || raw == ".." {
		return true
	}
	if len(raw) >= 2 && raw[1] == ':' {
		return true
	}
	return false
}

func isCopyableSingleFile(p string) bool {
	switch strings.ToLower(filepath.Ext(p)) {
	case ".gox", ".go", ".css":
		return !modfile.IsModFile(filepath.Base(p))
	default:
		return false
	}
}

func resolveCopyDestDir(
	absProj string,
	mf *modfile.ModFile,
	rawOut string,
	srcAbs string,
	srcIsDir bool,
) (destAbs string, destRelSlash string, err error) {
	out := strings.TrimSpace(rawOut)
	if out == "" {
		out = defaultCopyOutDir(absProj, mf, srcAbs, srcIsDir)
	}
	if filepath.IsAbs(out) || strings.HasPrefix(out, "/") || strings.HasPrefix(out, `\`) {
		return "", "", fmt.Errorf("--out %q must be a relative path inside the project root", rawOut)
	}

	destAbs = filepath.Clean(filepath.Join(absProj, filepath.FromSlash(out)))
	rel, err := filepath.Rel(absProj, destAbs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", "", fmt.Errorf("--out %q escapes project root %s", rawOut, absProj)
	}
	relSlash := filepath.ToSlash(rel)
	if relSlash == ".gox" || strings.HasPrefix(relSlash, ".gox/") {
		return "", "", fmt.Errorf("--out %q cannot target internal .gox/ build directory", rawOut)
	}
	if info, statErr := os.Stat(destAbs); statErr == nil && !info.IsDir() {
		return "", "", fmt.Errorf("--out %q exists and is a file (expected a target directory)", rawOut)
	}
	return destAbs, relSlash, nil
}

func defaultCopyOutDir(absProj string, mf *modfile.ModFile, srcAbs string, srcIsDir bool) string {
	// For a directory copy without --out, prefer core/<dirname> when core/ exists, otherwise <dirname>.
	if srcIsDir {
		base := sanitizeDirSegment(filepath.Base(srcAbs))
		if info, err := os.Stat(filepath.Join(absProj, "core")); err == nil && info.IsDir() {
			return filepath.ToSlash(filepath.Join("core", base))
		}
		return base
	}

	// For a single file copy without --out, reuse an existing UI/components alias or folder if present.
	if mf != nil {
		for _, preferred := range []string{"components", "ui"} {
			if target, ok := mf.Aliases[preferred]; ok {
				clean := filepath.ToSlash(filepath.Clean(target))
				if !strings.HasPrefix(clean, "..") && !strings.HasPrefix(clean, ".gox/") && filepath.Ext(clean) == "" {
					return clean
				}
			}
		}
	}
	for _, candidate := range []string{"core/components", "core/ui", "components", "ui"} {
		if info, err := os.Stat(filepath.Join(absProj, filepath.FromSlash(candidate))); err == nil && info.IsDir() {
			return candidate
		}
	}
	if info, err := os.Stat(filepath.Join(absProj, "core")); err == nil && info.IsDir() {
		return "core/components"
	}
	return "components"
}

func sanitizeDirSegment(raw string) string {
	// Strip `@version` or `-hash@version` suffixes when copying from a cached package dir.
	if at := strings.IndexByte(raw, '@'); at > 0 {
		raw = raw[:at]
	}
	s := sanitizeSlug(raw)
	if s == "" || s == "pkg" {
		return "components"
	}
	return s
}

func resolveCopyAliasAndMod(
	absProj string,
	mf *modfile.ModFile,
	destDirAbs string,
	destRelSlash string,
	explicitAlias string,
) (alias string, modTarget string, aliasTargetPath string, needsUpsert bool, err error) {
	if destRelSlash == "." {
		if explicitAlias != "" {
			return "", "", "", false, fmt.Errorf("cannot register --as %q on the project root directory '.' (use --out <subdir>)", explicitAlias)
		}
		modName := detectExistingDirModule(destDirAbs)
		return "root", modName, "./", false, nil
	}

	// Check if _mod.gox already maps an alias to destDirAbs (or an ancestor/child that would trigger W022/W023).
	var exactAlias string
	if mf != nil {
		for _, entry := range mf.Entries {
			if entry.Alias == "root" || entry.Local {
				continue
			}
			entryAbs := filepath.Clean(filepath.Join(absProj, filepath.FromSlash(entry.Target)))
			if entryAbs == destDirAbs {
				exactAlias = entry.Alias
				break
			}
		}
	}

	aliasTargetPath = "./" + strings.TrimSuffix(destRelSlash, "/") + "/"

	if exactAlias != "" {
		if explicitAlias != "" && sanitizeAliasIdentifier(explicitAlias) != exactAlias {
			return "", "", "", false, fmt.Errorf("directory %s is already mapped to alias %q in %s (cannot rebind to %q)", aliasTargetPath, exactAlias, mf.FileName, explicitAlias)
		}
		return exactAlias, exactAlias, aliasTargetPath, false, nil
	}

	// Choose alias name.
	if explicitAlias != "" {
		alias = sanitizeAliasIdentifier(explicitAlias)
	} else {
		alias = sanitizeAliasIdentifier(filepath.Base(destDirAbs))
	}
	alias = avoidReservedAlias(alias)

	// Validate that alias doesn't already point somewhere else in _mod.gox.
	if mf != nil {
		if existingTarget, exists := mf.Aliases[alias]; exists {
			existingAbs := filepath.Clean(filepath.Join(absProj, filepath.FromSlash(existingTarget)))
			if existingAbs != destDirAbs {
				if explicitAlias != "" {
					return "", "", "", false, fmt.Errorf("alias %q already points to %q in %s; choose a different --as alias or --out %s", alias, existingTarget, mf.FileName, existingTarget)
				}
				// Disambiguate automatically from parent path segments (e.g. core_modals) when inferred.
				disambig := sanitizeAliasIdentifier(strings.ReplaceAll(destRelSlash, "/", "_"))
				disambig = avoidReservedAlias(disambig)
				if _, dup2 := mf.Aliases[disambig]; dup2 {
					return "", "", "", false, fmt.Errorf("inferred alias %q already points to %q in %s; pass --as <alias>", alias, existingTarget, mf.FileName)
				}
				alias = disambig
			}
		}

		// Prevent W023 nested alias collisions before writing files.
		for _, entry := range mf.Entries {
			if entry.Alias == "root" || entry.Local {
				continue
			}
			entryAbs := filepath.Clean(filepath.Join(absProj, filepath.FromSlash(entry.Target)))
			if info, statErr := os.Stat(entryAbs); statErr == nil && !info.IsDir() {
				continue
			}
			if isNestedDirPath(entryAbs, destDirAbs) {
				// Parent directory is already an alias: check if sub-path imports work under parent alias!
				relSub, _ := filepath.Rel(entryAbs, destDirAbs)
				subImport := entry.Alias + "/" + filepath.ToSlash(relSub)
				if explicitAlias == "" {
					modName := detectExistingDirModule(destDirAbs)
					if modName == "" {
						modName = alias
					}
					return subImport, modName, aliasTargetPath, false, nil
				}
				return "", "", "", false, fmt.Errorf("target directory %s is inside existing alias %q (%s); omit --as to import via %q or pick a disjoint --out directory",
					aliasTargetPath, entry.Alias, entry.Target, subImport)
			}
			if isNestedDirPath(destDirAbs, entryAbs) {
				return "", "", "", false, fmt.Errorf("target directory %s would enclose existing alias %q (%s) in %s (W023); choose a disjoint --out directory",
					aliasTargetPath, entry.Alias, entry.Target, mf.FileName)
			}
		}
	}

	return alias, alias, aliasTargetPath, true, nil
}

func isNestedDirPath(parentAbs, childAbs string) bool {
	if parentAbs == childAbs {
		return false
	}
	rel, err := filepath.Rel(parentAbs, childAbs)
	if err != nil || rel == "." || rel == ".." {
		return false
	}
	return !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func sanitizeAliasIdentifier(raw string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_':
			b.WriteRune(r)
		case r == '-' || r == '.' || r == ' ':
			b.WriteByte('_')
		}
	}
	s := strings.Trim(b.String(), "_")
	if s == "" {
		return "components"
	}
	if s[0] >= '0' && s[0] <= '9' {
		s = "m_" + s
	}
	return s
}

var copyReservedAliases = map[string]string{
	"styles": "css", "runtime": "rt", "server": "srv", "gox": "gox_ui", "govex": "govex_ui",
	"bufio": "bufio_ui", "bytes": "bytes_ui", "context": "ctx_ui", "crypto": "crypto_ui",
	"database": "db_ui", "embed": "embed_ui", "encoding": "enc_ui", "errors": "err_ui",
	"flag": "flag_ui", "fmt": "fmt_ui", "html": "html_ui", "http": "http_ui",
	"io": "io_ui", "json": "json_ui", "log": "log_ui", "math": "math_ui",
	"mime": "mime_ui", "net": "net_ui", "os": "os_ui", "path": "path_ui",
	"reflect": "reflect_ui", "regexp": "regexp_ui", "sort": "sort_ui", "strconv": "strconv_ui",
	"strings": "strings_ui", "sync": "sync_ui", "syscall": "syscall_ui", "testing": "testing_ui",
	"text": "text_ui", "time": "time_ui", "unicode": "unicode_ui",
}

func avoidReservedAlias(alias string) string {
	if rep, ok := copyReservedAliases[alias]; ok {
		return rep
	}
	return alias
}

var modDeclLineRe = regexp.MustCompile(`(?m)^([ \t]*mod[ \t]+)([A-Za-z_][A-Za-z0-9_]*)(\b.*)$`)

func detectExistingDirModule(dirAbs string) string {
	entries, err := os.ReadDir(dirAbs)
	if err != nil {
		return ""
	}
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".gox" || modfile.IsModFile(e.Name()) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dirAbs, e.Name()))
		if err != nil {
			continue
		}
		if m := parseTopModDecl(string(data)); m != "" && m != "__app__" && m != "__route__" {
			return m
		}
	}
	return ""
}

func parseTopModDecl(src string) string {
	// Skip leading whitespace and line/block comments before `mod <ident>`.
	i := 0
	for i < len(src) {
		switch {
		case src[i] == ' ' || src[i] == '\t' || src[i] == '\r' || src[i] == '\n':
			i++
		case strings.HasPrefix(src[i:], "//"):
			nl := strings.IndexByte(src[i:], '\n')
			if nl < 0 {
				return ""
			}
			i += nl + 1
		case strings.HasPrefix(src[i:], "/*"):
			end := strings.Index(src[i+2:], "*/")
			if end < 0 {
				return ""
			}
			i += 2 + end + 2
		default:
			sub := src[i:]
			if m := modDeclLineRe.FindStringSubmatchIndex(sub); m != nil && m[0] == 0 {
				return sub[m[4]:m[5]]
			}
			return ""
		}
	}
	return ""
}

func rewriteTopModDecl(src, targetMod string) string {
	if targetMod == "" {
		return src
	}
	i := 0
	for i < len(src) {
		switch {
		case src[i] == ' ' || src[i] == '\t' || src[i] == '\r' || src[i] == '\n':
			i++
		case strings.HasPrefix(src[i:], "//"):
			nl := strings.IndexByte(src[i:], '\n')
			if nl < 0 {
				return src
			}
			i += nl + 1
		case strings.HasPrefix(src[i:], "/*"):
			end := strings.Index(src[i+2:], "*/")
			if end < 0 {
				return src
			}
			i += 2 + end + 2
		default:
			sub := src[i:]
			m := modDeclLineRe.FindStringSubmatchIndex(sub)
			if m == nil || m[0] != 0 {
				return src
			}
			curMod := sub[m[4]:m[5]]
			if curMod == "__app__" || curMod == "__route__" || curMod == targetMod {
				return src
			}
			return src[:i+m[4]] + targetMod + sub[m[5]:]
		}
	}
	return src
}

type copyPlanItem struct {
	relSlash string
	dstAbs   string
	data     []byte
}

func stageAndCopyFiles(
	srcAbs string,
	srcIsDir bool,
	destDirAbs string,
	topLevelMod string,
	force bool,
) ([]string, error) {
	var plan []copyPlanItem

	if !srcIsDir {
		data, err := os.ReadFile(srcAbs)
		if err != nil {
			return nil, err
		}
		base := filepath.Base(srcAbs)
		if strings.EqualFold(filepath.Ext(base), ".gox") && topLevelMod != "" {
			data = []byte(rewriteTopModDecl(string(data), topLevelMod))
		}
		plan = append(plan, copyPlanItem{
			relSlash: base,
			dstAbs:   filepath.Join(destDirAbs, base),
			data:     data,
		})
	} else {
		err := filepath.WalkDir(srcAbs, func(path string, d os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			rel, err := filepath.Rel(srcAbs, path)
			if err != nil {
				return err
			}
			if rel == "." {
				return nil
			}
			name := d.Name()
			if d.IsDir() {
				if shouldSkipCopiedDir(name) {
					return filepath.SkipDir
				}
				return nil
			}
			if !d.Type().IsRegular() || shouldSkipCopiedFile(name) {
				return nil
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			relSlash := filepath.ToSlash(rel)
			// Rewrite `mod <name>` for top-level `.gox` files directly inside `destDirAbs`
			// so they match the registered _mod.gox alias (preventing Vex E030).
			if !strings.Contains(relSlash, "/") && strings.EqualFold(filepath.Ext(name), ".gox") && topLevelMod != "" {
				data = []byte(rewriteTopModDecl(string(data), topLevelMod))
			}
			plan = append(plan, copyPlanItem{
				relSlash: relSlash,
				dstAbs:   filepath.Join(destDirAbs, rel),
				data:     data,
			})
			return nil
		})
		if err != nil {
			return nil, err
		}
	}

	if len(plan) == 0 {
		return nil, fmt.Errorf("no copyable files found in %s", srcAbs)
	}

	if !force {
		var conflicts []string
		for _, item := range plan {
			if _, err := os.Stat(item.dstAbs); err == nil {
				conflicts = append(conflicts, item.relSlash)
			}
		}
		if len(conflicts) > 0 {
			return nil, fmt.Errorf("refusing to overwrite existing file(s) in %s: %s (pass --force to overwrite)",
				destDirAbs, strings.Join(conflicts, ", "))
		}
	}

	copied := make([]string, 0, len(plan))
	for _, item := range plan {
		if err := os.MkdirAll(filepath.Dir(item.dstAbs), 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(item.dstAbs, item.data, 0o644); err != nil {
			return nil, err
		}
		copied = append(copied, item.relSlash)
	}
	return copied, nil
}

func shouldSkipCopiedDir(name string) bool {
	switch name {
	case ".git", ".gox", ".github", "node_modules", "dist":
		return true
	default:
		return false
	}
}

func shouldSkipCopiedFile(name string) bool {
	if modfile.IsModFile(name) {
		return true
	}
	switch name {
	case "_mod.lock", ".goxignore", ".govex-pkg.lock", "go.mod", "go.sum", "go.work", "go.work.sum":
		return true
	}
	return false
}
