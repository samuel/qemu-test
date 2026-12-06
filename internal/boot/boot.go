// Package boot resolves what to boot (the kernel plus, when a bundle supplies
// them, a matching modules tree and device tree) from the arch defaults and the
// -kernel/-bundle overrides.
package boot

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"samuelks.com/qemu-test/internal/arch"
	"samuelks.com/qemu-test/internal/bundler"
	"samuelks.com/qemu-test/internal/cache"
	"samuelks.com/qemu-test/internal/modules"
)

// Env is the resolved set of host artifacts needed to boot a guest.
type Env struct {
	KernelPath  string
	ModulesPath string // modules tree, or "" if none
	DTBPath     string // device tree to pass via -dtb, or "" if none
	LoaderPath  string // FreeBSD or OpenBSD EFI loader
	RootPath    string // OpenBSD files for the root image (ld.so, libraries, tools)
}

// Options carries the inputs Resolve needs.
type Options struct {
	Arch           arch.Arch
	KernelOverride string // -kernel path or URL (bare kernel)
	BundleOverride string // -bundle path or URL (kernel + modules + dtb)
	Refresh        bool   // re-validate a URL kernel or bundle against the remote
	WorkDir        string // temp dir to extract a local tarball bundle into
}

// Resolve resolves what to boot. Precedence: a -bundle override → a -kernel
// override → the arch's BundleConfig (built locally) → its BundleURL → its
// KernelURL → error. URL kernels and bundles are downloaded once and cached.
func Resolve(ctx context.Context, o Options) (Env, error) {
	a := o.Arch
	switch {
	case o.BundleOverride != "":
		return resolveBundle(ctx, a, o.BundleOverride, o.Refresh, o.WorkDir)
	case o.KernelOverride != "":
		kp, err := resolveBareKernel(ctx, o.KernelOverride, o.Refresh)
		return Env{KernelPath: kp}, err
	case a.BundleConfig != nil:
		return resolveBuiltBundle(ctx, a, o.Refresh, o.WorkDir)
	case a.BundleURL != "":
		return resolveBundle(ctx, a, a.BundleURL, o.Refresh, o.WorkDir)
	case a.KernelURL != "":
		kp, err := resolveBareKernel(ctx, a.KernelURL, o.Refresh)
		return Env{KernelPath: kp}, err
	default:
		return Env{}, fmt.Errorf("no kernel or bundle for %s; supply one with -kernel or -bundle <path-or-URL>", a)
	}
}

// resolveBuiltBundle builds the arch's BundleConfig into a boot bundle, then
// resolves it like a downloaded one. The build is deterministic, so it is cached
// by a hash of its config: a config change rebuilds, and refresh re-validates the
// upstream sources and rebuilds.
func resolveBuiltBundle(ctx context.Context, a arch.Arch, refresh bool, workDir string) (Env, error) {
	cacheDir, err := cache.CacheDir()
	if err != nil {
		return Env{}, err
	}
	cfgJSON, err := json.Marshal(a.BundleConfig)
	if err != nil {
		return Env{}, fmt.Errorf("encode bundle config for %s: %w", a, err)
	}
	builtPath := filepath.Join(cacheDir, cache.CacheKey(string(cfgJSON))+cache.BuiltBundleExt)
	if _, err := os.Stat(builtPath); err != nil || refresh {
		if err := bundler.Bundle(ctx, a.BundleConfig, builtPath, cacheDir, refresh); err != nil {
			return Env{}, fmt.Errorf("build bundle for %s: %w", a, err)
		}
	} else {
		slog.Debug("using cached built bundle", "target", a.String(), "path", builtPath)
	}
	return resolveBundle(ctx, a, builtPath, refresh, workDir)
}

// resolveBareKernel resolves a local path or http(s) URL to a host path,
// fetching and caching URL kernels.
func resolveBareKernel(ctx context.Context, src string, refresh bool) (string, error) {
	if !cache.IsHTTPURL(src) {
		path, err := filepath.Abs(src)
		if err != nil {
			return "", err
		}
		if _, err := os.Stat(path); err != nil {
			return "", fmt.Errorf("kernel %q: %w", src, err)
		}
		return path, nil
	}
	cacheDir, err := cache.CacheDir()
	if err != nil {
		return "", err
	}
	return cache.FetchKernel(ctx, nil, src, cacheDir, refresh)
}

// resolveBundle resolves a boot bundle from src, an http(s) URL (fetched,
// cached, extracted), a local tarball (extracted into workDir), or a local
// directory, into the kernel/modules/dtb paths it carries.
func resolveBundle(ctx context.Context, a arch.Arch, src string, refresh bool, workDir string) (Env, error) {
	var dir string
	if cache.IsHTTPURL(src) {
		cacheDir, err := cache.CacheDir()
		if err != nil {
			return Env{}, err
		}
		dir, err = cache.FetchBundle(ctx, nil, src, cacheDir, refresh)
		if err != nil {
			return Env{}, err
		}
	} else {
		abs, err := filepath.Abs(src)
		if err != nil {
			return Env{}, err
		}
		info, err := os.Stat(abs)
		if err != nil {
			return Env{}, fmt.Errorf("bundle %q: %w", src, err)
		}
		if info.IsDir() {
			dir = abs
		} else {
			dir = filepath.Join(workDir, "bundle")
			if err := cache.ExtractArchiveAtomic(abs, dir, workDir); err != nil {
				return Env{}, fmt.Errorf("extract bundle %q: %w", src, err)
			}
		}
	}
	return bundleEnv(a, dir)
}

// bundleEnv resolves the kernel/modules/dtb paths inside an extracted bundle,
// defaulting to the layout convention and honoring any arch overrides.
func bundleEnv(a arch.Arch, dir string) (Env, error) {
	switch a.GOOS {
	case "freebsd":
		return freebsdBundleEnv(dir)
	case "openbsd":
		return openbsdBundleEnv(dir)
	}
	kernelRel := a.BundleKernelPath
	if kernelRel == "" {
		kernelRel = "vmlinuz"
	}
	kernelPath := filepath.Join(dir, kernelRel)
	if _, err := os.Stat(kernelPath); err != nil {
		return Env{}, fmt.Errorf("bundle kernel %q: %w", kernelRel, err)
	}
	modulesDir, err := bundleModulesDir(a, dir)
	if err != nil {
		return Env{}, err
	}
	var dtbPath string
	if a.BundleDTBPath != "" {
		dtbPath = filepath.Join(dir, a.BundleDTBPath)
		if _, err := os.Stat(dtbPath); err != nil {
			return Env{}, fmt.Errorf("bundle dtb %q: %w", a.BundleDTBPath, err)
		}
	}
	return Env{KernelPath: kernelPath, ModulesPath: modulesDir, DTBPath: dtbPath}, nil
}

// freebsdBundleEnv resolves a FreeBSD bundle: the EFI loader "loader.efi", the
// kernel "kernel", and an optional "modules/" directory of .ko files.
func freebsdBundleEnv(dir string) (Env, error) {
	env := Env{
		LoaderPath: filepath.Join(dir, "loader.efi"),
		KernelPath: filepath.Join(dir, "kernel"),
	}
	for _, p := range []string{env.LoaderPath, env.KernelPath} {
		if _, err := os.Stat(p); err != nil {
			return Env{}, fmt.Errorf("FreeBSD bundle: %w", err)
		}
	}
	if md := filepath.Join(dir, "modules"); isModuleTree(md) {
		env.ModulesPath = md
	}
	return env, nil
}

// openbsdBundleEnv resolves an OpenBSD bundle: the kernel bsd, the EFI loader
// loader.efi, and the root/ tree copied into the root image, which must carry
// the dynamic loader.
func openbsdBundleEnv(dir string) (Env, error) {
	env := Env{
		KernelPath: filepath.Join(dir, "bsd"),
		LoaderPath: filepath.Join(dir, "loader.efi"),
		RootPath:   filepath.Join(dir, "root"),
	}
	for _, p := range []string{env.KernelPath, env.LoaderPath, filepath.Join(env.RootPath, "usr", "libexec", "ld.so")} {
		if _, err := os.Stat(p); err != nil {
			return Env{}, fmt.Errorf("OpenBSD bundle: %w", err)
		}
	}
	return env, nil
}

// bundleModulesDir locates the modules tree inside a bundle: the arch override
// if set, else "modules/", else the sole "lib/modules/<release>/". It returns ""
// and no error when the bundle carries no modules tree.
func bundleModulesDir(a arch.Arch, dir string) (string, error) {
	if a.BundleModulesPath != "" {
		md := filepath.Join(dir, a.BundleModulesPath)
		if isModuleTree(md) {
			return md, nil
		}
		return "", fmt.Errorf("bundle modules path %q is not a modules tree (no modules.dep or .ko files)", a.BundleModulesPath)
	}
	if md := filepath.Join(dir, "modules"); isModuleTree(md) {
		return md, nil
	}
	entries, err := os.ReadDir(filepath.Join(dir, "lib", "modules"))
	if err != nil {
		return "", nil // no lib/modules → no modules tree
	}
	var releases []string
	for _, e := range entries {
		if e.IsDir() && isModuleTree(filepath.Join(dir, "lib", "modules", e.Name())) {
			releases = append(releases, e.Name())
		}
	}
	switch len(releases) {
	case 0:
		return "", nil
	case 1:
		return filepath.Join(dir, "lib", "modules", releases[0]), nil
	default:
		return "", fmt.Errorf("bundle has multiple module trees under lib/modules (%s); set the arch BundleModulesPath", strings.Join(releases, ", "))
	}
}

// isModuleTree reports whether dir has a modules.dep or at least one .ko file,
// so a tree shipping only modules (e.g. an extracted netboot initrd) counts.
func isModuleTree(dir string) bool {
	if modules.HasModulesDep(dir) {
		return true
	}
	var found bool
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // an unreadable entry just means no .ko here
		}
		if !d.IsDir() && modules.IsKoFile(d.Name()) {
			found = true
			return fs.SkipAll
		}
		return nil
	})
	return found
}
