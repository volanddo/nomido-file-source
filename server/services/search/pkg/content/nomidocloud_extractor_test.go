package content_test

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	provider "github.com/cs3org/go-cs3apis/cs3/storage/provider/v1beta1"
	"github.com/opencloud-eu/opencloud/pkg/log"
	"github.com/opencloud-eu/opencloud/services/search/pkg/aiclient"
	"github.com/opencloud-eu/opencloud/services/search/pkg/config"
	"github.com/opencloud-eu/opencloud/services/search/pkg/content"
	"github.com/opencloud-eu/opencloud/services/search/pkg/nomidostore"
)

type fakeRetriever struct {
	data  []byte
	calls int
	watch string // directory listed on the first read of the body
	seen  int    // files found in watch during the first read
}

type watchReader struct {
	io.Reader
	f    *fakeRetriever
	done bool
}

func (w *watchReader) Read(p []byte) (int, error) {
	if !w.done && w.f.watch != "" {
		w.done = true
		m, _ := filepath.Glob(filepath.Join(w.f.watch, "*"))
		w.f.seen = len(m)
	}
	return w.Reader.Read(p)
}

func (f *fakeRetriever) Retrieve(context.Context, *provider.ResourceId) (io.ReadCloser, error) {
	f.calls++
	return io.NopCloser(&watchReader{Reader: bytes.NewReader(f.data), f: f}), nil
}

func buildZip(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func writeTemp(t *testing.T, name string, data []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// buildPDF writes a one-page PDF; stream is the page content stream.
func buildPDF(stream string) []byte {
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 300 200] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>",
		fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(stream), stream),
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>",
	}
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n")
	offsets := make([]int, len(objs))
	for i, o := range objs {
		offsets[i] = buf.Len()
		fmt.Fprintf(&buf, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	xref := buf.Len()
	fmt.Fprintf(&buf, "xref\n0 %d\n0000000000 65535 f \n", len(objs)+1)
	for _, off := range offsets {
		fmt.Fprintf(&buf, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, xref)
	return buf.Bytes()
}

func textPDF() []byte {
	return buildPDF("BT /F1 18 Tf 20 100 Td (Bonjour \xe9t\xe9 et bienvenue dans ce document) Tj ET")
}

func scannedPDF() []byte { return buildPDF("q 100 0 0 100 10 10 cm Q") }

type fixture struct {
	n     *content.Nomido
	store *nomidostore.Store
	ret   *fakeRetriever
	tmp   string
}

func newFixture(t *testing.T, aiURL string) *fixture {
	t.Helper()
	data := t.TempDir()
	tmp := filepath.Join(data, "nomidocloud", "tmp")
	store, err := nomidostore.Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	cfg := &config.Config{ContentExtractionSizeLimit: 1 << 20}
	cfg.Engine.Bleve.Datapath = data
	cfg.AI = config.AI{URL: aiURL, APIKey: "key", MaxDocumentBytes: 1 << 20, MaxVideoBytes: 1 << 20, MaxTextBytes: 1 << 20}
	ai := aiclient.New(cfg.AI, log.NopLogger())
	n, err := content.NewNomidoExtractor(nil, log.NopLogger(), cfg, store, ai)
	if err != nil {
		t.Fatal(err)
	}
	ret := &fakeRetriever{}
	n.Retriever = ret
	return &fixture{n: n, store: store, ret: ret, tmp: tmp}
}

func info(name, mime string, size int, etag string) *provider.ResourceInfo {
	return &provider.ResourceInfo{
		Id:       &provider.ResourceId{StorageId: "st", SpaceId: "sp", OpaqueId: "res-" + name},
		Type:     provider.ResourceType_RESOURCE_TYPE_FILE,
		Name:     name,
		MimeType: mime,
		Size:     uint64(size),
		Etag:     etag,
	}
}

func (f *fixture) kinds(t *testing.T) map[nomidostore.JobKind]bool {
	t.Helper()
	out := map[nomidostore.JobKind]bool{}
	for {
		j, ok, err := f.store.Queue().Next(time.Now().Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			return out
		}
		out[j.Kind] = true
	}
}

func TestNomidoText(t *testing.T) {
	f := newFixture(t, "http://127.0.0.1:1")
	units := utf16.Encode([]rune("héllo wörld"))
	data := []byte{0xFF, 0xFE}
	for _, u := range units {
		data = append(data, byte(u), byte(u>>8))
	}
	f.ret.data = data
	doc, err := f.n.Extract(context.Background(), info("note.txt", "text/plain", len(data), "e1"))
	if err != nil {
		t.Fatal(err)
	}
	if doc.Content != "héllo wörld" {
		t.Fatalf("content = %q", doc.Content)
	}
	if !f.kinds(t)[nomidostore.JobEmbed] {
		t.Fatal("embed job not queued")
	}
	got, err := content.ExtractPlainText(strings.NewReader("ok\xffbad"), 100)
	if err != nil || got != "ok�bad" {
		t.Fatalf("invalid bytes: %q %v", got, err)
	}
}

func TestNomidoOffice(t *testing.T) {
	docx := buildZip(t, map[string]string{"word/document.xml": `<w:document xmlns:w="x"><w:body><w:p><w:r><w:t>Hello</w:t></w:r><w:r><w:t> docx</w:t></w:r></w:p></w:body></w:document>`})
	xlsx := buildZip(t, map[string]string{
		"xl/sharedStrings.xml":     `<sst><si><t>Shared cell</t></si></sst>`,
		"xl/worksheets/sheet1.xml": `<worksheet><sheetData><row><c t="s"><v>0</v></c><c><v>4242</v></c></row></sheetData></worksheet>`,
	})
	pptx := buildZip(t, map[string]string{"ppt/slides/slide1.xml": `<p:sld xmlns:a="a"><a:p><a:r><a:t>Slide text</a:t></a:r></a:p></p:sld>`})
	odt := buildZip(t, map[string]string{"content.xml": `<office:document-content><text:p>Para <text:span>one</text:span></text:p><text:h>Title</text:h></office:document-content>`})

	cases := []struct {
		name string
		data []byte
		want []string
		odf  bool
		skip string
	}{
		{"a.docx", docx, []string{"Hello docx"}, false, ""},
		{"b.xlsx", xlsx, []string{"Shared cell", "4242"}, false, "\n0\n"},
		{"c.pptx", pptx, []string{"Slide text"}, false, ""},
		{"d.odt", odt, []string{"Para one", "Title"}, true, ""},
		{"e.ods", odt, []string{"Para one"}, true, ""},
		{"f.odp", odt, []string{"Title"}, true, ""},
	}
	for _, c := range cases {
		p := writeTemp(t, c.name, c.data)
		var got string
		var err error
		if c.odf {
			got, err = content.ExtractODF(p)
		} else {
			got, err = content.ExtractOOXML(p)
		}
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Fatalf("%s: %q missing in %q", c.name, w, got)
			}
		}
	}

	// end to end through Extract
	f := newFixture(t, "")
	f.ret.data = docx
	doc, err := f.n.Extract(context.Background(), info("a.docx", "application/vnd.openxmlformats-officedocument.wordprocessingml.document", len(docx), "e2"))
	if err != nil || !strings.Contains(doc.Content, "Hello docx") {
		t.Fatalf("extract docx: %q %v", doc.Content, err)
	}
}

func TestNomidoPDF(t *testing.T) {
	data := textPDF()
	p := writeTemp(t, "a.pdf", data)
	text, pages, err := content.ExtractPDFText(p, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if pages != 1 || !strings.Contains(text, "Bonjour") {
		t.Fatalf("pages=%d text=%q", pages, text)
	}
	if _, _, err := content.ExtractPDFText(writeTemp(t, "bad.pdf", []byte("not a pdf")), 1<<20); err == nil {
		t.Fatal("expected an error for a broken pdf")
	}
	if _, _, err := content.ExtractPDFText(p, 10); err == nil {
		t.Fatal("expected an error above maxBytes")
	}

	f := newFixture(t, "http://127.0.0.1:1")
	f.ret.data = data
	doc, err := f.n.Extract(context.Background(), info("a.pdf", "application/pdf", len(data), "e3"))
	if err != nil || !strings.Contains(doc.Content, "Bonjour") {
		t.Fatalf("extract pdf: %q %v", doc.Content, err)
	}
	k := f.kinds(t)
	if !k[nomidostore.JobEmbed] || k[nomidostore.JobOCR] {
		t.Fatalf("jobs = %v", k)
	}
}

func TestNomidoScannedPDFEnqueuesOCR(t *testing.T) {
	f := newFixture(t, "http://127.0.0.1:1")
	data := scannedPDF()
	f.ret.data = data
	if _, err := f.n.Extract(context.Background(), info("scan.pdf", "application/pdf", len(data), "e4")); err != nil {
		t.Fatal(err)
	}
	k := f.kinds(t)
	if !k[nomidostore.JobOCR] || k[nomidostore.JobEmbed] {
		t.Fatalf("jobs = %v", k)
	}
}

func TestNomidoImageVideoJobs(t *testing.T) {
	f := newFixture(t, "http://127.0.0.1:1")
	ctx := context.Background()
	if _, err := f.n.Extract(ctx, info("a.png", "image/png", 100, "e5")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.n.Extract(ctx, info("a.mp4", "video/mp4", 100, "e6")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.n.Extract(ctx, info("big.mp4", "video/mp4", 2<<20, "e7")); err != nil {
		t.Fatal(err)
	}
	n, _ := f.store.Queue().Len()
	k := f.kinds(t)
	if n != 2 || !k[nomidostore.JobImage] || !k[nomidostore.JobVideo] {
		t.Fatalf("jobs = %d %v", n, k)
	}
	if f.ret.calls != 0 {
		t.Fatal("media must not be downloaded by the extractor")
	}
}

func TestNomidoNoAI(t *testing.T) {
	f := newFixture(t, "")
	ctx := context.Background()
	f.ret.data = []byte("some text")
	doc, err := f.n.Extract(ctx, info("a.txt", "text/plain", 9, "e8"))
	if err != nil || doc.Content != "some text" {
		t.Fatalf("%q %v", doc.Content, err)
	}
	pdf := scannedPDF()
	f.ret.data = pdf
	if _, err := f.n.Extract(ctx, info("s.pdf", "application/pdf", len(pdf), "e9")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.n.Extract(ctx, info("a.png", "image/png", 10, "e10")); err != nil {
		t.Fatal(err)
	}
	if n, _ := f.store.Queue().Len(); n != 0 {
		t.Fatalf("%d jobs queued with AI off", n)
	}
}

func TestNomidoCache(t *testing.T) {
	f := newFixture(t, "http://127.0.0.1:1")
	ctx := context.Background()
	f.ret.data = []byte("cached text")
	ri := info("a.txt", "text/plain", 11, "same")
	if _, err := f.n.Extract(ctx, ri); err != nil {
		t.Fatal(err)
	}
	if f.ret.calls != 1 {
		t.Fatalf("calls = %d", f.ret.calls)
	}
	doc, err := f.n.Extract(ctx, ri)
	if err != nil || doc.Content != "cached text" || f.ret.calls != 1 {
		t.Fatalf("second extract: %q calls=%d %v", doc.Content, f.ret.calls, err)
	}
	ri2 := info("a.txt", "text/plain", 11, "changed")
	f.ret.data = []byte("new text!!!")
	if doc, _ := f.n.Extract(ctx, ri2); doc.Content != "new text!!!" || f.ret.calls != 2 {
		t.Fatalf("new version: %q calls=%d", doc.Content, f.ret.calls)
	}
}

func TestZipBomb(t *testing.T) {
	var ratio bytes.Buffer
	zw := zip.NewWriter(&ratio)
	w, _ := zw.Create("word/document.xml")
	chunk := make([]byte, 1<<20)
	for i := 0; i < 32; i++ {
		_, _ = w.Write(chunk)
	}
	_ = zw.Close()
	if _, err := content.ExtractOOXML(writeTemp(t, "ratio.docx", ratio.Bytes())); err == nil {
		t.Fatal("ratio bomb accepted")
	}

	var stored bytes.Buffer
	zw = zip.NewWriter(&stored)
	for i := 0; i < 100; i++ {
		w, _ := zw.CreateHeader(&zip.FileHeader{Name: fmt.Sprintf("s%d.bin", i), Method: zip.Store})
		_, _ = w.Write(bytes.Repeat([]byte{byte(i), 1, 2, 3}, 1<<18))
	}
	_ = zw.Close()
	if _, err := content.ExtractODF(writeTemp(t, "stored.odt", stored.Bytes())); err == nil {
		t.Fatal("100 MiB of stored entries accepted")
	}

	var many bytes.Buffer
	zw = zip.NewWriter(&many)
	for i := 0; i < 600; i++ {
		w, _ := zw.Create(fmt.Sprintf("f%d.txt", i))
		_, _ = w.Write([]byte("x"))
	}
	_ = zw.Close()
	if _, err := content.ExtractODF(writeTemp(t, "many.odt", many.Bytes())); err == nil {
		t.Fatal("zip with 600 entries accepted")
	}
}

func TestTempCleanup(t *testing.T) {
	f := newFixture(t, "")
	data := textPDF()
	f.ret.data = data
	f.ret.watch = f.tmp
	if _, err := f.n.Extract(context.Background(), info("a.pdf", "application/pdf", len(data), "e11")); err != nil {
		t.Fatal(err)
	}
	if f.ret.seen != 1 {
		t.Fatalf("expected the temp copy under the configured dir while extracting, found %d files", f.ret.seen)
	}
	broken := []byte("%PDF-1.4 broken")
	f.ret.data = broken
	_, _ = f.n.Extract(context.Background(), info("b.pdf", "application/pdf", len(broken), "e12"))
	if st, err := os.Stat(f.tmp); err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("configured temp dir missing or not 0700: %v", err)
	}
	var left []string
	_ = filepath.Walk(f.tmp, func(p string, st os.FileInfo, err error) error {
		if err == nil && !st.IsDir() {
			left = append(left, p)
		}
		return nil
	})
	if len(left) != 0 {
		t.Fatalf("temp files left: %v", left)
	}
}

func TestClassifyAndVersion(t *testing.T) {
	cases := map[string]content.Family{
		"a.go": content.FamilyText, "a.PDF": content.FamilyPDF, "a.docx": content.FamilyOOXML,
		"a.odt": content.FamilyODF, "a.bin": content.FamilyOther,
	}
	for name, want := range cases {
		if got := content.Classify(name, ""); got != want {
			t.Errorf("%s: %v want %v", name, got, want)
		}
	}
	if content.Classify("x", "image/png") != content.FamilyImage || content.Classify("x", "video/mp4") != content.FamilyVideo || content.Classify("x", "text/plain") != content.FamilyText {
		t.Error("mime classification")
	}
	if v := content.ResourceVersion(&provider.ResourceInfo{Etag: "abc"}); v != "abc" {
		t.Errorf("etag version %q", v)
	}
	if v := content.ResourceVersion(&provider.ResourceInfo{Size: 7}); v != "0-7" {
		t.Errorf("fallback version %q", v)
	}
}

func TestTruncateUTF8(t *testing.T) {
	if got := content.TruncateUTF8("aé", 2); got != "a" {
		t.Fatalf("got %q", got)
	}
	if got := content.TruncateUTF8("abc", 10); got != "abc" {
		t.Fatalf("got %q", got)
	}
}
