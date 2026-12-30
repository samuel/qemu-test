package bundler

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
)

// abiPlaceholder is the token substituted with the resolved kernel ABI in a
// DebianRef's AbiDep and Package templates.
const abiPlaceholder = "{abi}"

type Config struct {
	Sources []Source `json:"sources"`
}

// Source describes one input to a bundle build: a plain source downloads a
// single file to Dst, an archive source selects files from it via Files. The
// download location is exactly one of an explicit URL, a Debian package, a
// FreeBSD package, or a file of an OpenBSD release.
type Source struct {
	URL     string            `json:"url,omitempty"`
	Debian  *DebianRef        `json:"debian,omitempty"`  // resolve URL from a Debian Packages index
	FreeBSD *FreeBSDPkgRef    `json:"freebsd,omitempty"` // resolve URL from a FreeBSD pkgbase index
	OpenBSD *OpenBSDSetRef    `json:"openbsd,omitempty"` // resolve URL and digest from the newest OpenBSD release
	Archive bool              `json:"archive,omitempty"`
	Dst     string            `json:"dst,omitempty"`     // output path for a plain file
	Files   map[string]string `json:"files,omitempty"`   // glob -> dst, archive sources only
	Replace bool              `json:"replace,omitempty"` // replace files of earlier sources instead of failing
}

// DebianRef resolves a source URL from a Debian repository's "Packages" index
// rather than pinning a version, so a bundle tracks the suite's latest point
// release. A kernel package has its ABI in its name, which Via and AbiDep find;
// other packages leave both empty. See resolveDebianURL.
type DebianRef struct {
	Mirror    string `json:"mirror"`           // repository root, e.g. https://deb.debian.org/debian
	Suite     string `json:"suite"`            // release suite, e.g. trixie or unstable
	Component string `json:"component"`        // archive component, e.g. main
	Arch      string `json:"arch"`             // Debian architecture, e.g. amd64, arm64, ppc64
	Via       string `json:"via,omitempty"`    // meta-package whose Depends names the current ABI
	AbiDep    string `json:"abiDep,omitempty"` // dependency template, e.g. linux-image-{abi}-amd64
	Package   string `json:"package"`          // package name, {abi} substituted when Via is set
}

// label identifies the source in error and log messages; a Debian, FreeBSD, or
// OpenBSD source has no URL until it is resolved.
func (s Source) label() string {
	switch {
	case s.URL != "":
		return s.URL
	case s.Debian != nil:
		return "debian:" + s.Debian.Package
	case s.FreeBSD != nil:
		return "freebsd:" + s.FreeBSD.Package
	case s.OpenBSD != nil:
		return "openbsd:" + s.OpenBSD.Arch + "/" + s.OpenBSD.File
	default:
		return "?"
	}
}

// locations counts the download locations the source sets.
func (s Source) locations() int {
	var n int
	if s.URL != "" {
		n++
	}
	if s.Debian != nil {
		n++
	}
	if s.FreeBSD != nil {
		n++
	}
	if s.OpenBSD != nil {
		n++
	}
	return n
}

func (d *DebianRef) validate() error {
	for _, f := range []struct{ name, val string }{
		{"mirror", d.Mirror}, {"suite", d.Suite}, {"component", d.Component},
		{"arch", d.Arch}, {"package", d.Package},
	} {
		if f.val == "" {
			return fmt.Errorf("%s is required", f.name)
		}
	}
	if (d.Via == "") != (d.AbiDep == "") {
		return errors.New("via and abiDep must be set together")
	}
	if d.Via == "" {
		if strings.Contains(d.Package, abiPlaceholder) {
			return fmt.Errorf("package %q has the %s placeholder, which needs via and abiDep", d.Package, abiPlaceholder)
		}
		return nil
	}
	if !strings.Contains(d.AbiDep, abiPlaceholder) {
		return fmt.Errorf("abiDep %q must contain the %s placeholder", d.AbiDep, abiPlaceholder)
	}
	if !strings.Contains(d.Package, abiPlaceholder) {
		return fmt.Errorf("package %q must contain the %s placeholder", d.Package, abiPlaceholder)
	}
	return nil
}

// LoadConfig reads and validates the JSON bundle config.
func LoadConfig(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}
	var cfg Config
	if err := json.Unmarshal(b, &cfg); err != nil {
		return nil, fmt.Errorf("parse config %q: %w", path, err)
	}
	if len(cfg.Sources) == 0 {
		return nil, errors.New("config has no sources")
	}
	for i, s := range cfg.Sources {
		if n := s.locations(); n != 1 {
			return nil, fmt.Errorf("source %d (%s): exactly one of \"url\", \"debian\", \"freebsd\", or \"openbsd\" is required", i, s.label())
		}
		if s.Debian != nil {
			if err := s.Debian.validate(); err != nil {
				return nil, fmt.Errorf("source %d: debian: %w", i, err)
			}
		}
		if s.FreeBSD != nil {
			if err := s.FreeBSD.validate(); err != nil {
				return nil, fmt.Errorf("source %d: freebsd: %w", i, err)
			}
		}
		if s.OpenBSD != nil {
			if err := s.OpenBSD.validate(); err != nil {
				return nil, fmt.Errorf("source %d: openbsd: %w", i, err)
			}
		}
		switch {
		case s.Archive && len(s.Files) == 0:
			return nil, fmt.Errorf("source %d (%s): an archive source requires a non-empty \"files\" map", i, s.label())
		case !s.Archive && s.Dst == "":
			return nil, fmt.Errorf("source %d (%s): a plain source requires \"dst\"", i, s.label())
		case !s.Archive && len(s.Files) > 0:
			return nil, fmt.Errorf("source %d (%s): \"files\" is only valid with \"archive\": true", i, s.label())
		}
	}
	return &cfg, nil
}
