package web

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/jancona/m17-web/internal/auth"
	"github.com/jancona/m17-web/internal/backup"
	"github.com/jancona/m17-web/internal/platform"
)

// The Backup page: download a backup of the settings, restore one (upload,
// check, then restore and restart), and the copies kept from before
// restores. Before an admin password exists, /setup/restore offers the
// restore part, so a new hotspot can be set up from a backup.

// pendingRestore is an uploaded backup waiting for Restore, per session.
type pendingRestore struct {
	Name  string // the file's name, or the copy's
	Check platform.BackupCheck
	data  []byte
	at    time.Time
}

// pendingKept is how long an uploaded backup waits for Restore.
const pendingKept = 30 * time.Minute

// backupView is what the Backup page's panels show.
type backupView struct {
	Pending *pendingRestore
	Restore platform.JobStatus
	Copies  []platform.BackupCopy
	Error   string // a problem with the last upload
	// Setup: shown in the setup flow, not the admin pages
	Setup bool
	// Unsupported: the system is too old for backups
	Unsupported bool
}

// Restarting: the restore finished and the hotspot is restarting.
func (v backupView) Restarting() bool { return v.Restore.State == "ok" }

func (s *Server) backupRoutes() {
	s.mux.HandleFunc("GET /admin/backup/download", s.downloadBackup)
	s.mux.HandleFunc("GET /admin/backup/copy/{name}", s.downloadCopy)
	s.mux.HandleFunc("POST /admin/backup/upload", s.uploadBackup)
	s.mux.HandleFunc("POST /admin/backup/use-copy", s.useCopy)
	s.mux.HandleFunc("POST /admin/backup/restore", s.restoreBackup)
	s.mux.HandleFunc("POST /admin/backup/cancel", s.cancelRestore)
	s.mux.HandleFunc("GET /setup/restore", s.setupRestore)
}

// restoreAccess lets a logged-in user in, and anyone while there's no
// admin password yet (anyone can run setup then too). setup reports which.
func (s *Server) restoreAccess(w http.ResponseWriter, r *http.Request, sess *auth.Session) (ok, setup bool) {
	set, err := s.plat.AdminPasswordSet()
	if err != nil {
		s.fail(w, r, err)
		return false, false
	}
	if !set {
		return true, true
	}
	if !sess.LoggedIn {
		http.Redirect(w, r, "/setup/login", http.StatusFound)
		return false, false
	}
	return true, false
}

// restoreBack is where the restore forms go back to.
func restoreBack(setup bool) string {
	if setup {
		return "/setup/restore"
	}
	return "/admin/backup#restore"
}

func (s *Server) downloadBackup(w http.ResponseWriter, r *http.Request) {
	sess := s.sessions.Get(w, r)
	if !s.adminAccess(w, r, sess) {
		return
	}
	data, err := s.plat.CreateBackup(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	name := "m17-backup.zip"
	if b, err := backup.Read(bytes.NewReader(data), int64(len(data))); err == nil {
		name = b.FileName()
	}
	s.log.Info("backup downloaded", "file", name)
	sendZip(w, name, data)
}

func (s *Server) downloadCopy(w http.ResponseWriter, r *http.Request) {
	sess := s.sessions.Get(w, r)
	if !s.adminAccess(w, r, sess) {
		return
	}
	name := r.PathValue("name")
	if !backup.CopyName.MatchString(name) {
		http.NotFound(w, r)
		return
	}
	data, err := s.plat.BackupCopy(r.Context(), name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	sendZip(w, name, data)
}

func sendZip(w http.ResponseWriter, name string, data []byte) {
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", name))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", fmt.Sprint(len(data)))
	w.Write(data)
}

// uploadBackup checks an uploaded backup and keeps it for Restore.
func (s *Server) uploadBackup(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, platform.MaxBackup+64<<10)
	sess := s.sessions.Get(w, r)
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			http.Error(w, fmt.Sprintf("That file is too big to be a backup (over %d MB).", platform.MaxBackup>>20), http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "Bad upload: "+err.Error(), http.StatusBadRequest)
		return
	}
	if !s.checkCSRF(w, r, sess) {
		return
	}
	ok, setup := s.restoreAccess(w, r, sess)
	if !ok {
		return
	}
	f, fh, err := r.FormFile("backup")
	if err != nil {
		s.setBackupError(sess, "Choose a backup file first.")
		http.Redirect(w, r, restoreBack(setup), http.StatusSeeOther)
		return
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, platform.MaxBackup+1))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.checkPending(r.Context(), sess, fh.Filename, data)
	http.Redirect(w, r, restoreBack(setup), http.StatusSeeOther)
}

// useCopy offers a pre-restore copy for Restore.
func (s *Server) useCopy(w http.ResponseWriter, r *http.Request) {
	sess := s.sessions.Get(w, r)
	if !s.checkCSRF(w, r, sess) || !s.adminAccess(w, r, sess) {
		return
	}
	name := r.PostFormValue("name")
	data, err := s.plat.BackupCopy(r.Context(), name)
	if err != nil {
		s.setBackupError(sess, "That copy couldn't be read: "+err.Error())
	} else {
		s.checkPending(r.Context(), sess, name, data)
	}
	http.Redirect(w, r, "/admin/backup#restore", http.StatusSeeOther)
}

// checkPending checks backup data and keeps it for the session.
func (s *Server) checkPending(ctx context.Context, sess *auth.Session, name string, data []byte) {
	if len(data) > platform.MaxBackup {
		s.setBackupError(sess, fmt.Sprintf("That file is too big to be a backup (over %d MB).", platform.MaxBackup>>20))
		return
	}
	c, err := s.plat.CheckBackup(ctx, data)
	if err != nil {
		s.setBackupError(sess, "The backup couldn't be checked: "+err.Error())
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, p := range s.pending {
		if time.Since(p.at) > pendingKept {
			delete(s.pending, id)
		}
	}
	delete(s.backupErrors, sess.ID)
	p := &pendingRestore{Name: name, Check: c, at: time.Now()}
	if c.OK() {
		// A backup that can't be restored is shown, not kept
		p.data = data
	}
	s.pending[sess.ID] = p
}

func (s *Server) setBackupError(sess *auth.Session, msg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.pending, sess.ID)
	s.backupErrors[sess.ID] = msg
}

func (s *Server) restoreBackup(w http.ResponseWriter, r *http.Request) {
	sess := s.sessions.Get(w, r)
	if !s.checkCSRF(w, r, sess) {
		return
	}
	ok, setup := s.restoreAccess(w, r, sess)
	if !ok {
		return
	}
	s.mu.Lock()
	p := s.pending[sess.ID]
	s.mu.Unlock()
	if p == nil || p.data == nil || time.Since(p.at) > pendingKept {
		s.setBackupError(sess, "Upload the backup again: it was waiting too long.")
		http.Redirect(w, r, restoreBack(setup), http.StatusSeeOther)
		return
	}
	// A new hotspot has no name or host keys of its own worth keeping
	keep := !setup && r.PostFormValue("keep_identity") == "on"
	if err := s.plat.StartRestore(r.Context(), p.data, keep); err != nil {
		s.setBackupError(sess, "The restore didn't start: "+err.Error())
		http.Redirect(w, r, restoreBack(setup), http.StatusSeeOther)
		return
	}
	s.log.Info("restoring a backup", "file", p.Name, "hostname", p.Check.Hostname, "keep_identity", keep)
	s.mu.Lock()
	delete(s.pending, sess.ID)
	s.mu.Unlock()
	http.Redirect(w, r, restoreBack(setup), http.StatusSeeOther)
}

func (s *Server) cancelRestore(w http.ResponseWriter, r *http.Request) {
	sess := s.sessions.Get(w, r)
	if !s.checkCSRF(w, r, sess) {
		return
	}
	ok, setup := s.restoreAccess(w, r, sess)
	if !ok {
		return
	}
	s.mu.Lock()
	delete(s.pending, sess.ID)
	delete(s.backupErrors, sess.ID)
	s.mu.Unlock()
	http.Redirect(w, r, restoreBack(setup), http.StatusSeeOther)
}

// loadBackupView fills the Backup page's panels for the session.
func (s *Server) loadBackupView(ctx context.Context, sess *auth.Session, setup bool) (backupView, error) {
	v := backupView{Setup: setup}
	var err error
	if v.Restore, err = s.plat.JobStatus(ctx, "restore"); err != nil {
		return v, err
	}
	if !setup {
		v.Copies, err = s.plat.BackupCopies(ctx)
		if errors.Is(err, platform.ErrUnsupported) {
			v.Unsupported = true
		} else if err != nil {
			return v, err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if p := s.pending[sess.ID]; p != nil && time.Since(p.at) <= pendingKept {
		v.Pending = p
	}
	v.Error = s.backupErrors[sess.ID]
	return v, nil
}

// setupRestore is the restore part of the Backup page, in the setup flow.
func (s *Server) setupRestore(w http.ResponseWriter, r *http.Request) {
	sess := s.sessions.Get(w, r)
	ok, setup := s.restoreAccess(w, r, sess)
	if !ok {
		return
	}
	if !setup {
		http.Redirect(w, r, "/admin/backup#restore", http.StatusFound)
		return
	}
	v, err := s.loadBackupView(r.Context(), sess, true)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	p := &page{Title: "Restore a backup", CSRF: sess.CSRF, Backup: &v}
	if v.Restore.Running() {
		p.Refresh = 3
	} else if v.Restarting() {
		p.Refresh, p.RefreshURL = 20, "/"
	}
	s.render(w, r, http.StatusOK, "restore", p)
}

// backupItemTitles name the items of a backup for the check's summary.
var backupItemTitles = map[string]string{
	"gateway":       "Gateway settings (station, radio, reflector)",
	"overridehosts": "Override host file",
	"screen":        "Status screen",
	"wifi":          "WiFi networks",
	"system":        "Hostname, time zone, m17 password and SSH password logins",
	"updates":       "Automatic updates",
	"adminpassword": "Admin password",
	"setupdone":     "Setup finished",
	"sshkeys":       "SSH keys",
	"hostkeys":      "SSH host keys (the hotspot's identity for SSH)",
}
