// Package releasepolicy checks data from a repository, never commands.
// A policy describes review duties. It cannot authorize a build or publish.
package releasepolicy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

const Path = "release-policy.json"
const MaxBytes = 8192

type Policy struct {
	Schema   int       `json:"schema"`
	Products []Product `json:"products"`
}
type Product struct {
	ID                   string            `json:"id"`
	VersionFile          string            `json:"version_file"`
	HistoryFile          string            `json:"history_file"`
	RequireCompatibility bool              `json:"require_compatibility,omitempty"`
	ClientCompatibility  *ClientScope      `json:"client_compatibility,omitempty"`
	Reliability          *ReliabilityScope `json:"reliability,omitempty"`
	Recipes              []string          `json:"recipes,omitempty"`
	Requirements         []Requirement     `json:"requirements"`
}
type Requirement struct {
	Role string `json:"role"`
	Text string `json:"text"`
}

// Reader also accepts files from an exact server-side Git bundle.
type Reader func(string, int64) ([]byte, error)

// Directory walks relative to the chosen checkout. Never follow repository
// symlinks, open a device for writing, or wait for a FIFO writer.
func Directory(root string) Reader {
	return func(name string, limit int64) ([]byte, error) {
		if !validPath(name) {
			return nil, errors.New("invalid policy input path")
		}
		flags := unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NOFOLLOW | unix.O_NONBLOCK
		fd, err := unix.Open(root, flags|unix.O_DIRECTORY, 0)
		if err != nil {
			return nil, errors.New("release policy root unavailable")
		}
		parts := strings.Split(name, "/")
		for i, part := range parts {
			f := flags
			if i < len(parts)-1 {
				f |= unix.O_DIRECTORY
			}
			child, err := unix.Openat(fd, part, f, 0)
			unix.Close(fd)
			if err != nil {
				return nil, err
			}
			fd = child
		}
		file := os.NewFile(uintptr(fd), name)
		defer file.Close()
		var stat unix.Stat_t
		if err := unix.Fstat(fd, &stat); err != nil {
			return nil, err
		}
		if stat.Mode&unix.S_IFMT != unix.S_IFREG || stat.Size > limit || stat.Uid != uint32(os.Geteuid()) && stat.Uid != 0 || stat.Mode&0002 != 0 || stat.Nlink != 1 {
			return nil, errors.New("unsafe or oversized release input")
		}
		b, err := io.ReadAll(io.LimitReader(file, limit+1))
		if int64(len(b)) > limit {
			return nil, errors.New("oversized release input")
		}
		return b, err
	}
}

var slug = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9._-]{0,79}$")

func validPath(p string) bool {
	if !fs.ValidPath(p) || len(p) > 240 {
		return false
	}
	for _, segment := range strings.Split(p, "/") {
		if !slug.MatchString(segment) {
			return false
		}
	}
	return true
}

// Reject duplicate keys, case aliases and nested ambiguity before Go's
// case-insensitive struct decoder can silently choose one value.
func decode(data []byte, dst any) error {
	if !utf8.Valid(data) || !json.Valid(data) {
		return errors.New("invalid release JSON")
	}
	d := json.NewDecoder(bytes.NewReader(data))
	var value func(int) error
	value = func(depth int) error {
		if depth > 8 {
			return errors.New("release JSON too deep")
		}
		t, err := d.Token()
		if err != nil {
			return err
		}
		if t == nil {
			return errors.New("null is not a release policy value")
		}
		if t != json.Delim('{') && t != json.Delim('[') {
			return nil
		}
		keys := map[string]bool{}
		for d.More() {
			if t == json.Delim('{') {
				k, err := d.Token()
				if err != nil {
					return err
				}
				s, ok := k.(string)
				if !ok || strings.ToLower(s) != s || keys[s] {
					return errors.New("invalid or duplicate release field")
				}
				keys[s] = true
			}
			if err := value(depth + 1); err != nil {
				return err
			}
		}
		_, err = d.Token()
		return err
	}
	if err := value(0); err != nil {
		return err
	}
	d = json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	return d.Decode(dst)
}

func Load(root string) (*Policy, error) { return Read(Directory(root)) }

func Read(read Reader) (*Policy, error) {
	data, err := read(Path, MaxBytes)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("cannot read %s: %w", Path, err)
	}
	var p Policy
	if len(data) > MaxBytes || decode(data, &p) != nil || p.Schema != 1 || len(p.Products) == 0 || len(p.Products) > 16 {
		return nil, errors.New("invalid release-policy.json schema or product list")
	}
	ids := map[string]bool{}
	recipes := map[string]bool{}
	directories := map[string]bool{}
	for _, pr := range p.Products {
		if !slug.MatchString(pr.ID) || ids[pr.ID] || !validPath(pr.VersionFile) || !validPath(pr.HistoryFile) || pr.VersionFile == pr.HistoryFile || len(pr.Requirements) == 0 || len(pr.Requirements) > 16 || len(pr.Recipes) > 16 {
			return nil, errors.New("invalid product, release paths or requirements")
		}
		ids[pr.ID] = true
		if scope := pr.ClientCompatibility; scope != nil {
			if err := scope.validate(); err != nil {
				return nil, fmt.Errorf("product %s: %w", pr.ID, err)
			}
			key := strings.ToLower(scope.Directory)
			if directories[key] {
				return nil, errors.New("each product requires its own client assessment directory")
			}
			directories[key] = true
		}
		if scope := pr.Reliability; scope != nil {
			key := strings.ToLower(scope.Directory)
			if scope.Schema != 1 || pr.ClientCompatibility == nil || !validPath(scope.Directory) || directories[key] {
				return nil, fmt.Errorf("product %s: reliability requires schema 1, client compatibility and a separate relative directory", pr.ID)
			}
			directories[key] = true
		}
		for _, path := range pr.Recipes {
			if !validPath(path) || recipes[path] {
				return nil, errors.New("invalid or ambiguous release recipe")
			}
			recipes[path] = true
		}
		for _, r := range pr.Requirements {
			if (r.Role != "author" && r.Role != "reviewer") || strings.TrimSpace(r.Text) == "" || len(r.Text) > 512 || strings.IndexFunc(r.Text, unicode.IsControl) >= 0 {
				return nil, errors.New("invalid release requirement")
			}
		}
	}
	return &p, nil
}

func (p *Policy) Select(id string) (Product, error) {
	if p == nil {
		return Product{}, errors.New("no release-policy.json in this repository")
	}
	for _, product := range p.Products {
		if product.ID == id || id == "" && len(p.Products) == 1 {
			return product, nil
		}
	}
	return Product{}, errors.New("choose a declared release policy product ID")
}

// Match resolves an internal product by its tracked recipe. A single policy
// without a recipe mapping applies to all products in its repository.
func (p *Policy) Match(path string) (Product, error) {
	for _, product := range p.Products {
		if slices.Contains(product.Recipes, path) || len(p.Products) == 1 && len(product.Recipes) == 0 {
			return product, nil
		}
	}
	return Product{}, errors.New("no release policy matches this recipe")
}
