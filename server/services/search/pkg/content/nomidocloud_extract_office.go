package content

import (
	"archive/zip"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"path"
	"sort"
	"strings"
)

// SEC-3 guards against zip bombs and oversized XML.
const (
	maxZipEntries      = 500
	maxZipRatio        = 100
	maxZipTotal        = 64 << 20
	maxZipEntryBytes   = 64 << 20
	maxOfficeTextBytes = 64 << 20
	zipRatioMinSize    = 1 << 20
)

type xmlWalk struct {
	capture map[string]bool   // elements whose character data is collected
	seps    map[string]string // separator written at the end of an element
	cellRaw bool              // spreadsheet sheet: skip shared-string indexes
}

func openZip(p string) (*zip.ReadCloser, error) {
	zr, err := zip.OpenReader(p)
	if err != nil {
		return nil, err
	}
	if len(zr.File) > maxZipEntries {
		zr.Close()
		return nil, errors.New("archive has too many entries")
	}
	var total uint64
	for _, f := range zr.File {
		total += f.UncompressedSize64
		if total > maxZipTotal {
			zr.Close()
			return nil, errors.New("archive is too large when uncompressed")
		}
		if f.UncompressedSize64 > zipRatioMinSize && f.CompressedSize64 > 0 &&
			f.UncompressedSize64/f.CompressedSize64 > maxZipRatio {
			zr.Close()
			return nil, errors.New("archive compression ratio is too high")
		}
	}
	return zr, nil
}

func walkEntry(f *zip.File, w xmlWalk, sb *strings.Builder) error {
	rc, err := f.Open()
	if err != nil {
		return err
	}
	defer rc.Close()

	dec := xml.NewDecoder(io.LimitReader(rc, maxZipEntryBytes))
	dec.Strict = false
	dec.Entity = nil
	depth := 0
	cellType := ""
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			name := t.Name.Local
			if w.cellRaw && name == "c" {
				cellType = ""
				for _, a := range t.Attr {
					if a.Name.Local == "t" {
						cellType = a.Value
					}
				}
			}
			if w.capture[name] && !(w.cellRaw && name == "v" && cellType == "s") {
				depth++
			}
		case xml.EndElement:
			name := t.Name.Local
			if w.capture[name] && !(w.cellRaw && name == "v" && cellType == "s") && depth > 0 {
				depth--
			}
			if s, ok := w.seps[name]; ok && depth == 0 {
				sb.WriteString(s)
			}
		case xml.CharData:
			if depth > 0 {
				sb.Write(t)
			}
		}
		if sb.Len() > maxOfficeTextBytes {
			return nil
		}
	}
}

// ExtractOOXML extracts the text of a docx, xlsx or pptx file.
func ExtractOOXML(p string) (string, error) {
	zr, err := openZip(p)
	if err != nil {
		return "", err
	}
	defer zr.Close()

	files := map[string]*zip.File{}
	var names []string
	for _, f := range zr.File {
		files[f.Name] = f
		names = append(names, f.Name)
	}
	sort.Strings(names)

	var sb strings.Builder
	found := false
	run := func(name string, w xmlWalk) error {
		found = true
		return walkEntry(files[name], w, &sb)
	}

	if _, ok := files["word/document.xml"]; ok {
		w := xmlWalk{capture: map[string]bool{"t": true}, seps: map[string]string{"p": "\n"}}
		if err := run("word/document.xml", w); err != nil {
			return "", err
		}
	}
	if _, ok := files["xl/sharedStrings.xml"]; ok {
		w := xmlWalk{capture: map[string]bool{"t": true}, seps: map[string]string{"si": "\n"}}
		if err := run("xl/sharedStrings.xml", w); err != nil {
			return "", err
		}
	}
	for _, n := range names {
		switch {
		case strings.HasPrefix(n, "xl/worksheets/") && path.Ext(n) == ".xml":
			w := xmlWalk{capture: map[string]bool{"t": true, "v": true}, seps: map[string]string{"c": " ", "row": "\n"}, cellRaw: true}
			if err := run(n, w); err != nil {
				return "", err
			}
		case strings.HasPrefix(n, "ppt/slides/slide") && path.Ext(n) == ".xml":
			w := xmlWalk{capture: map[string]bool{"t": true}, seps: map[string]string{"p": "\n"}}
			if err := run(n, w); err != nil {
				return "", err
			}
		}
	}
	if !found {
		return "", errors.New("not an OOXML document")
	}
	return sb.String(), nil
}

// ExtractODF extracts the text of an odt, ods or odp file.
func ExtractODF(p string) (string, error) {
	zr, err := openZip(p)
	if err != nil {
		return "", err
	}
	defer zr.Close()

	for _, f := range zr.File {
		if f.Name != "content.xml" {
			continue
		}
		var sb strings.Builder
		w := xmlWalk{
			capture: map[string]bool{"p": true, "h": true},
			seps:    map[string]string{"p": "\n", "h": "\n"},
		}
		if err := walkEntry(f, w, &sb); err != nil {
			return "", err
		}
		return sb.String(), nil
	}
	return "", fmt.Errorf("content.xml not found")
}
