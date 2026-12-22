package app

import (
	"archive/zip"
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/semyonfox/seol/internal/markdown"
)

func isMarkdownPath(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".md", ".markdown":
		return true
	default:
		return false
	}
}

func RenderCLI(args []string) error {
	flags := flag.NewFlagSet("render", flag.ContinueOnError)
	title := flags.String("title", "", "override document title")
	outPath := flags.String("o", "", "write HTML to file instead of stdout")
	noMermaid := flags.Bool("no-mermaid", false, "keep mermaid blocks as plain code")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 1 {
		return errors.New("usage: seol render [--title TITLE] [--no-mermaid] [-o FILE.html] FILE.md")
	}
	source := flags.Arg(0)
	raw, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	stem := strings.TrimSuffix(filepath.Base(source), filepath.Ext(source))
	res, err := markdown.Render(raw, markdown.Options{
		Title:          *title,
		FallbackTitle:  cleanTitle(stem),
		DisableMermaid: *noMermaid,
	})
	if err != nil {
		return err
	}
	for _, w := range res.Warnings {
		fmt.Fprintln(os.Stderr, "seol:", w)
	}
	if *outPath == "" {
		_, err = os.Stdout.Write(res.HTML)
		return err
	}
	return os.WriteFile(*outPath, res.HTML, 0o644)
}

func prepareMarkdownUpload(source, titleOverride string) (upload string, inMemory []byte, uploadName string, cleanup func(), err error) {
	cleanup = func() {}
	raw, err := os.ReadFile(source)
	if err != nil {
		return "", nil, "", cleanup, err
	}
	stem := strings.TrimSuffix(filepath.Base(source), filepath.Ext(source))
	res, err := markdown.Render(raw, markdown.Options{
		Title:         titleOverride,
		FallbackTitle: cleanTitle(stem),
	})
	if err != nil {
		return "", nil, "", cleanup, err
	}
	for _, w := range res.Warnings {
		fmt.Fprintln(os.Stderr, "seol:", w)
	}

	if reason, _, err := passiveHTMLViolationReader(bytes.NewReader(res.HTML), false); err != nil {
		return "", nil, "", cleanup, err
	} else if reason != "" {
		return "", nil, "", cleanup, fmt.Errorf("compiled Markdown contains disallowed %s", reason)
	}

	baseDir := filepath.Dir(source)
	assetsToBundle := existingLocalAssets(baseDir, res.LocalAssets)
	if len(assetsToBundle) == 0 {
		return "", res.HTML, stem + ".html", cleanup, nil
	}

	zipPath, err := bundleMarkdownZIP(res.HTML, baseDir, assetsToBundle)
	if err != nil {
		return "", nil, "", cleanup, err
	}
	return zipPath, nil, stem + ".zip", func() { _ = os.Remove(zipPath) }, nil
}

func existingLocalAssets(baseDir string, refs []string) []string {
	var found []string
	for _, rel := range refs {
		if _, err := os.Lstat(filepath.Join(baseDir, filepath.FromSlash(rel))); err == nil {
			found = append(found, rel)
		}
	}
	return found
}

func bundleMarkdownZIP(indexHTML []byte, baseDir string, refs []string) (string, error) {
	root, err := os.OpenRoot(baseDir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	tmp, err := os.CreateTemp("", "seol-*.zip")
	if err != nil {
		return "", err
	}
	zw := zip.NewWriter(tmp)
	w, err := zw.Create("index.html")
	if err == nil {
		_, err = w.Write(indexHTML)
	}
	for _, rel := range refs {
		if err != nil {
			break
		}
		err = addFileToZIP(zw, root, rel)
	}
	if closeErr := errors.Join(err, zw.Close(), tmp.Close()); closeErr != nil {
		_ = os.Remove(tmp.Name())
		return "", closeErr
	}
	return tmp.Name(), nil
}

// every local file enters an upload here, so one place refuses links. root also
// stops a path swapped for a link after the check from leaving the source
func addFileToZIP(zw *zip.Writer, root *os.Root, name string) error {
	var info os.FileInfo
	for end := 1; end <= len(name); end++ {
		if end < len(name) && name[end] != '/' {
			continue
		}
		var err error
		if info, err = root.Lstat(name[:end]); err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("symbolic links are not supported: %s", filepath.Join(root.Name(), name[:end]))
		}
	}
	if info == nil || !info.Mode().IsRegular() {
		return fmt.Errorf("only regular files are supported: %s", filepath.Join(root.Name(), name))
	}
	in, err := root.Open(name)
	if err != nil {
		return err
	}
	defer in.Close()
	opened, err := in.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(info, opened) {
		return fmt.Errorf("file changed while publishing: %s", filepath.Join(root.Name(), name))
	}
	header, err := zip.FileInfoHeader(opened)
	if err != nil {
		return err
	}
	header.Name = name
	header.Method = zip.Deflate
	out, err := zw.CreateHeader(header)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return err
}
