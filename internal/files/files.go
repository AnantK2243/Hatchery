package files

import (
	"archive/zip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// MaxFileSize is the maximum size allowed when reading or writing file contents in memory (5 MB).
const MaxFileSize = 5 << 20

// ErrInvalidPath indicates a path traversal attempt, malformed path, or invalid target type.
var ErrInvalidPath = errors.New("invalid path")

// ErrTooLarge indicates a file exceeds the allowed size limit.
var ErrTooLarge = errors.New("file too large")

// Entry describes a file or directory inside a server's working directory.
type Entry struct {
	Name    string    `json:"name"`
	Size    int64     `json:"size"`
	ModTime time.Time `json:"mod_time"`
	IsDir   bool      `json:"is_dir"`
}

// SafePath resolves rel under root, rejecting null bytes and path traversal escapes.
func SafePath(root, rel string) (string, error) {
	if strings.ContainsRune(root, '\x00') || strings.ContainsRune(rel, '\x00') {
		return "", fmt.Errorf("%w: null byte in path", ErrInvalidPath)
	}
	if root == "" {
		return "", fmt.Errorf("%w: empty root", ErrInvalidPath)
	}
	root = filepath.Clean(root)
	rel = strings.TrimLeft(rel, `/\`)
	if rel == "" || rel == "." {
		return root, nil
	}

	target := filepath.Clean(filepath.Join(root, rel))
	if target == root {
		return target, nil
	}
	relCheck, err := filepath.Rel(root, target)
	if err != nil || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%w: %q escapes root", ErrInvalidPath, rel)
	}
	if root != "." {
		prefix := root
		if !strings.HasSuffix(prefix, string(filepath.Separator)) {
			prefix += string(filepath.Separator)
		}
		if !strings.HasPrefix(target, prefix) {
			return "", fmt.Errorf("%w: %q escapes root", ErrInvalidPath, rel)
		}
	}
	return target, nil
}

// List returns entries in the directory at rel under root, sorted directories first then by name case-insensitively.
func List(root, rel string) ([]Entry, error) {
	dir, err := SafePath(root, rel)
	if err != nil {
		return nil, err
	}

	dirEntries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}

	entries := make([]Entry, 0, len(dirEntries))
	for _, de := range dirEntries {
		fi, err := de.Info()
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, err
		}
		entries = append(entries, Entry{
			Name:    fi.Name(),
			Size:    fi.Size(),
			ModTime: fi.ModTime(),
			IsDir:   de.IsDir(),
		})
	}

	sort.Slice(entries, func(i, j int) bool {
		if entries[i].IsDir != entries[j].IsDir {
			return entries[i].IsDir
		}
		li := strings.ToLower(entries[i].Name)
		lj := strings.ToLower(entries[j].Name)
		if li != lj {
			return li < lj
		}
		return entries[i].Name < entries[j].Name
	})
	return entries, nil
}

// Read returns the contents of a file under root, refusing directories and files larger than MaxFileSize.
func Read(root, rel string) ([]byte, error) {
	target, err := SafePath(root, rel)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(target)
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		return nil, fmt.Errorf("%w: path is a directory", ErrInvalidPath)
	}
	if info.Size() > MaxFileSize {
		return nil, fmt.Errorf("%w: file exceeds %d bytes", ErrTooLarge, MaxFileSize)
	}
	return os.ReadFile(target)
}

// Write creates or overwrites a file at rel under root, ensuring parent directories exist.
func Write(root, rel string, data []byte) error {
	target, err := SafePath(root, rel)
	if err != nil {
		return err
	}
	if target == filepath.Clean(root) {
		return fmt.Errorf("%w: cannot write to root directory", ErrInvalidPath)
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	return os.WriteFile(target, data, 0o644)
}

// SaveUpload streams an uploaded file into relDir under root.
// filename may include relative subdirectories (e.g. from folder uploads); path traversal is rejected.
func SaveUpload(root, relDir, filename string, r io.Reader) (string, error) {
	if filename == "" || strings.ContainsRune(filename, '\x00') {
		return "", fmt.Errorf("%w: invalid upload filename", ErrInvalidPath)
	}
	norm := strings.ReplaceAll(filename, `\`, "/")
	norm = strings.TrimLeft(norm, "/")
	if norm == "" || norm == "." || norm == ".." {
		return "", fmt.Errorf("%w: invalid upload filename", ErrInvalidPath)
	}
	for _, seg := range strings.Split(norm, "/") {
		if seg == ".." {
			return "", fmt.Errorf("%w: invalid upload filename", ErrInvalidPath)
		}
	}

	relFile := filepath.FromSlash(norm)
	target, err := SafePath(root, filepath.Join(relDir, relFile))
	if err != nil {
		return "", err
	}
	if target == filepath.Clean(root) {
		return "", fmt.Errorf("%w: invalid upload target", ErrInvalidPath)
	}
	if info, err := os.Stat(target); err == nil && info.IsDir() {
		return "", fmt.Errorf("%w: target is a directory", ErrInvalidPath)
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return "", err
	}

	f, err := os.Create(target)
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(f, r); err != nil {
		_ = f.Close()
		_ = os.Remove(target)
		return "", err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(target)
		return "", err
	}
	return norm, nil
}

// ZipDir streams the contents of dir as a zip archive directly to w.
// Symlinks are skipped.
func ZipDir(w io.Writer, dir string) error {
	zw := zip.NewWriter(w)
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == dir {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		zipName := filepath.ToSlash(rel)
		if d.IsDir() {
			_, err := zw.Create(zipName + "/")
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		hdr, err := zip.FileInfoHeader(info)
		if err != nil {
			return err
		}
		hdr.Name = zipName
		hdr.Method = zip.Deflate
		entryWriter, err := zw.CreateHeader(hdr)
		if err != nil {
			return err
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(entryWriter, f)
		_ = f.Close()
		return copyErr
	})
	if err != nil {
		_ = zw.Close()
		return err
	}
	return zw.Close()
}

// Unzip extracts the zip archive at rel into its parent directory under root, returning the count of extracted files.
func Unzip(root, rel string) (int, error) {
	zipPath, err := SafePath(root, rel)
	if err != nil {
		return 0, err
	}

	targetDir := filepath.Dir(zipPath)
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return 0, err
	}
	defer zr.Close()

	count := 0
	for _, f := range zr.File {
		if f.Mode()&os.ModeSymlink != 0 {
			continue
		}
		entryRel := filepath.FromSlash(strings.ReplaceAll(f.Name, `\`, "/"))
		if filepath.IsAbs(entryRel) {
			return count, fmt.Errorf("%w: zip entry %q has absolute path", ErrInvalidPath, f.Name)
		}

		dst, err := SafePath(targetDir, entryRel)
		if err != nil {
			return count, err
		}
		// Ensure destination also remains strictly within root.
		relToRoot, err := filepath.Rel(filepath.Clean(root), dst)
		if err != nil || relToRoot == ".." || strings.HasPrefix(relToRoot, ".."+string(filepath.Separator)) {
			return count, fmt.Errorf("%w: zip entry %q escapes root", ErrInvalidPath, f.Name)
		}

		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(dst, 0o755); err != nil {
				return count, err
			}
			continue
		}
		if dst == targetDir {
			return count, fmt.Errorf("%w: invalid zip entry %q", ErrInvalidPath, f.Name)
		}
		if err := extractZipFile(f, dst); err != nil {
			return count, err
		}
		count++
	}
	return count, nil
}

func extractZipFile(f *zip.File, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	rc, err := f.Open()
	if err != nil {
		return err
	}
	defer rc.Close()

	mode := os.FileMode(0o644)
	if f.Mode()&0o111 != 0 {
		mode |= 0o111
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, rc); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

// Delete removes the file or directory at rel under root, refusing to delete root itself.
func Delete(root, rel string) error {
	target, err := SafePath(root, rel)
	if err != nil {
		return err
	}
	if target == filepath.Clean(root) {
		return fmt.Errorf("%w: cannot delete root directory", ErrInvalidPath)
	}
	return os.RemoveAll(target)
}
