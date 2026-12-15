package web

import (
	"bytes"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/jancona/m17-web/internal/backup"
)

// upload posts file data to /admin/backup/upload with the CSRF token from
// page.
func (h *harness) upload(c *http.Client, page, name string, data []byte) (int, string) {
	h.t.Helper()
	_, _, body := h.get(c, page)
	m := csrfRE.FindStringSubmatch(body)
	if m == nil {
		h.t.Fatalf("no CSRF token on %s", page)
	}
	var b bytes.Buffer
	mw := multipart.NewWriter(&b)
	mw.WriteField("csrf", m[1])
	fw, _ := mw.CreateFormFile("backup", name)
	fw.Write(data)
	mw.Close()
	resp, err := c.Post(h.ts.URL+"/admin/backup/upload", mw.FormDataContentType(), &b)
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	return resp.StatusCode, resp.Header.Get("Location")
}

func TestBackupDownloadAndRestore(t *testing.T) {
	h := newHarness(t)
	h.runWizard(h.client)

	resp, err := h.client.Get(h.ts.URL + "/admin/backup/download")
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/zip" {
		t.Fatalf("download: %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if cd := resp.Header.Get("Content-Disposition"); !strings.Contains(cd, `filename="m17-backup-m17-hotspot-`) {
		t.Errorf("Content-Disposition = %q", cd)
	}
	b, err := backup.Read(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("downloaded backup: %v", err)
	}
	callsign := b.Callsign

	// Logged out: no backup
	other := h.newClient()
	resp, _ = other.Get(h.ts.URL + "/admin/backup/download")
	resp.Body.Close()
	if resp.StatusCode == 200 {
		t.Error("backup downloaded without logging in")
	}

	// Upload: checked, shown, not restored yet
	code, loc := h.upload(h.client, "/admin/backup", "mine.zip", data)
	h.expectRedirect(code, loc, "/admin/backup#restore")
	_, _, body := h.get(h.client, "/admin/backup")
	for _, want := range []string{"mine.zip", callsign, "Restore and restart", "are the same as this hotspot", "Everything in the backup", "The same as this hotspot's, so nothing changes"} {
		if !strings.Contains(body, want) {
			t.Errorf("check page lacks %q", want)
		}
	}
	// A backup of this same hotspot: nothing to keep
	if strings.Contains(body, "keep_identity") {
		t.Error("keep-identity choice offered for this hotspot's own backup")
	}
	if strings.Contains(body, "replaced by the backup") {
		t.Error("this hotspot's own backup lists items as replaced")
	}

	// Renamed since: the name would change, so the choice is offered
	code, loc, _ = h.postFrom(h.client, "/admin/network", "/admin/network/hostname", url.Values{"hostname": {"renamed"}})
	h.expectRedirect(code, loc, "/admin/network#hostname")
	h.upload(h.client, "/admin/backup", "mine.zip", data)
	_, _, body = h.get(h.client, "/admin/backup")
	for _, want := range []string{"Name: renamed → <strong>m17-hotspot</strong>", "Is this card replacing m17-hotspot?", "keep the name renamed", `name="keep_identity" value="on"`} {
		if !strings.Contains(body, want) {
			t.Errorf("check page lacks %q", want)
		}
	}
	if st, _ := h.fake.JobStatus(t.Context(), "restore"); st.State != "" {
		t.Fatal("restored before Restore")
	}

	code, loc, _ = h.postFrom(h.client, "/admin/backup", "/admin/backup/restore", url.Values{"keep_identity": {"on"}})
	h.expectRedirect(code, loc, "/admin/backup#restore")
	if !h.fake.RestoredKeepIdentity {
		t.Error("keep identity not passed")
	}
	_, _, body = h.get(h.client, "/admin/backup")
	if !strings.Contains(body, "The hotspot is restarting") {
		t.Errorf("no restarting notice:\n%s", body)
	}
	// The copy saved before it
	if !strings.Contains(body, "/admin/backup/copy/pre-restore-") {
		t.Error("no pre-restore copy listed")
	}
}

func TestBackupRefused(t *testing.T) {
	h := newHarness(t)
	h.runWizard(h.client)
	code, loc := h.upload(h.client, "/admin/backup", "notes.zip", []byte("not a zip"))
	h.expectRedirect(code, loc, "/admin/backup#restore")
	_, _, body := h.get(h.client, "/admin/backup")
	if !strings.Contains(body, "this backup can't be restored") || !strings.Contains(body, "ZIP") {
		t.Errorf("refusal not shown:\n%s", body[strings.Index(body, `id="restore"`):])
	}
	if strings.Contains(body, "Restore and restart") {
		t.Error("Restore offered for a bad file")
	}
	// Restore without a good upload does nothing
	h.postFrom(h.client, "/admin/backup", "/admin/backup/restore", url.Values{})
	if st, _ := h.fake.JobStatus(t.Context(), "restore"); st.State != "" {
		t.Error("restored a refused backup")
	}
}

// TestSetupRestore: before setup, a backup can be restored without a
// login, and without the keep-identity choice.
func TestSetupRestore(t *testing.T) {
	h := newHarness(t)
	data, err := h.fake.CreateBackup(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	_, _, body := h.get(h.client, "/setup/password")
	if !strings.Contains(body, `href="/setup/restore"`) {
		t.Error("the password step has no restore link")
	}
	code, loc := h.upload(h.client, "/setup/restore", "b.zip", data)
	h.expectRedirect(code, loc, "/setup/restore")
	_, _, body = h.get(h.client, "/setup/restore")
	if !strings.Contains(body, "Restore and restart") || strings.Contains(body, "keep_identity") {
		t.Errorf("setup restore page:\n%s", body)
	}
	code, loc, _ = h.postFrom(h.client, "/setup/restore", "/admin/backup/restore", url.Values{"keep_identity": {"on"}})
	h.expectRedirect(code, loc, "/setup/restore")
	if h.fake.RestoredKeepIdentity {
		t.Error("setup restore kept the identity")
	}

	// Once a password is set, the setup restore page needs a login
	h2 := newHarness(t)
	h2.runWizard(h2.client)
	other := h2.newClient()
	code, loc, _ = h2.get(other, "/setup/restore")
	h2.expectRedirect(code, loc, "/setup/login")
}
