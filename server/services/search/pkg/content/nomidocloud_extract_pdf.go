package content

import (
	"fmt"
	"os"
	"strings"

	"github.com/ledongthuc/pdf"
)

const (
	maxPDFPages     = 500
	maxPDFTextBytes = 64 << 20
)

// ExtractPDFText extracts the text layer of the PDF at path. It returns the
// text and the page count. A panic of the parser is turned into an error.
func ExtractPDFText(path string, maxBytes uint64) (text string, pages int, err error) {
	defer func() {
		if r := recover(); r != nil {
			text, pages, err = "", 0, fmt.Errorf("pdf parser failure: %v", r)
		}
	}()

	st, err := os.Stat(path)
	if err != nil {
		return "", 0, err
	}
	if maxBytes > 0 && uint64(st.Size()) > maxBytes {
		return "", 0, fmt.Errorf("pdf exceeds %d bytes", maxBytes)
	}

	f, rd, err := pdf.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()

	pages = rd.NumPage()
	var sb strings.Builder
	fonts := map[string]*pdf.Font{}
	for i := 1; i <= pages && i <= maxPDFPages; i++ {
		t, perr := rd.Page(i).GetPlainText(fonts)
		if perr != nil {
			continue
		}
		sb.WriteString(t)
		sb.WriteByte('\n')
		if sb.Len() > maxPDFTextBytes {
			break
		}
	}
	return sb.String(), pages, nil
}
