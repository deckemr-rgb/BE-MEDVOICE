package users

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"medvoice-server/internal/pkg/auditlog"
	"medvoice-server/internal/pkg/database"
	"medvoice-server/internal/pkg/identity"
	"medvoice-server/internal/pkg/password"
)

type service struct {
	repo    Repository
	audit   auditlog.Recorder
	limiter Limiter
	now     func() time.Time
}

func NewService(repo Repository, audit auditlog.Recorder, limiter Limiter) Service {
	return &service{repo: repo, audit: audit, limiter: limiter, now: time.Now}
}

// permUserManage: izin yang menandai "pengelola pengguna" (sama dengan middleware.PermUserManage; fitur tidak perlu
// mengimpor middleware hanya untuk satu konstanta di lapisan service).
const permUserManage = "user:manage"

func norm(s string) string { return strings.TrimSpace(s) }

func checkIdentity(email, nip string) error {
	if email != "" && !emailRe.MatchString(email) {
		return ErrEmailInvalid
	}
	if nip != "" && !nipRe.MatchString(nip) {
		return ErrNIPInvalid
	}
	if email == "" && nip == "" {
		return ErrIdentityRequired // login memakai email atau NIP
	}
	return nil
}

// resolvePassword: (kata sandi, dibuat otomatis?). Kosong -> acak, ditampilkan SEKALI kepada admin.
func resolvePassword(given string) (string, bool, error) {
	if given == "" {
		pw, err := password.Random()
		return pw, true, err
	}
	if len(given) < password.MinLen {
		return "", false, ErrPasswordTooShort
	}
	return given, false, nil
}

func (s *service) List(ctx context.Context, clientID, me uuid.UUID, q string) (ListResponse, error) {
	accounts, err := s.repo.List(ctx, clientID)
	if err != nil {
		return ListResponse{}, err
	}
	needle := strings.ToLower(strings.TrimSpace(q))
	items := make([]UserResponse, 0, len(accounts))
	for _, a := range accounts {
		if needle != "" && !strings.Contains(strings.ToLower(a.DisplayName+" "+a.Email+" "+a.NIP+" "+a.Username), needle) {
			continue
		}
		items = append(items, ToUserResponse(a, me, s.now()))
	}
	roles, err := s.repo.RolesFor(ctx, nil, clientID)
	if err != nil {
		return ListResponse{}, err
	}
	out := ListResponse{Total: len(items), Items: items, Roles: make([]string, len(roles)), RoleLabels: map[string]string{}}
	for i, r := range roles {
		out.Roles[i] = r.Code
		out.RoleLabels[r.Code] = r.Label
	}
	return out, nil
}

func (s *service) Create(ctx context.Context, by auditlog.Actor, clientID uuid.UUID, req CreateRequest) (CreatedResponse, error) {
	return s.CreateIn(ctx, nil, by, clientID, req)
}

func (s *service) CreateIn(ctx context.Context, db database.DBTX, by auditlog.Actor, clientID uuid.UUID, req CreateRequest) (CreatedResponse, error) {
	roles, err := s.repo.RolesFor(ctx, db, clientID)
	if err != nil {
		return CreatedResponse{}, err
	}
	if len(roles) == 0 {
		return CreatedResponse{}, ErrHospitalNotFound
	}
	role := norm(req.Role)
	if role == "" {
		role = roles[0].Code
	}
	if !hasRole(roles, role) {
		return CreatedResponse{}, ErrRoleInvalid
	}
	email, nip := strings.ToLower(norm(req.Email)), norm(req.NIP)
	if err := checkIdentity(email, nip); err != nil {
		return CreatedResponse{}, err
	}
	username := norm(req.Username)
	if username == "" {
		if email != "" {
			username, _, _ = strings.Cut(email, "@")
			if !usernameRe.MatchString(username) { // bagian depan email terlalu pendek (mis. "sa@"): pakai email utuh tanpa '@'
				username = strings.ReplaceAll(email, "@", ".")
			}
		} else {
			username = nip
		}
	}
	if !usernameRe.MatchString(username) {
		return CreatedResponse{}, ErrUsernameInvalid
	}
	pw, generated, err := resolvePassword(req.Password)
	if err != nil {
		return CreatedResponse{}, err
	}
	hash, err := password.Hash(pw)
	if err != nil {
		return CreatedResponse{}, err
	}
	simrsID := norm(req.SimrsUserID)
	if simrsID == "" {
		simrsID = username
	}
	a := identity.Account{ClientID: clientID, SimrsUserID: simrsID, Username: username, PasswordHash: hash, DisplayName: norm(req.DisplayName),
		Email: email, NIP: nip, Role: role, Title: norm(req.Title), MustChangePassword: !req.PasswordPermanent}
	if err := s.repo.Create(ctx, db, &a); err != nil {
		return CreatedResponse{}, err
	}
	e := by.Entry("admin.user_created")
	e.ClientID, e.Entity, e.EntityID, e.After = clientID, "users", a.ID.String(), map[string]any{"role": role}
	if err := s.audit.Record(ctx, db, e); err != nil {
		return CreatedResponse{}, err
	}
	out := CreatedResponse{ID: a.ID, Username: username}
	if generated {
		out.TemporaryPassword = pw
	}
	return out, nil
}

func (s *service) Update(ctx context.Context, by auditlog.Actor, clientID, userID uuid.UUID, req UpdateRequest) error {
	roles, err := s.repo.RolesFor(ctx, nil, clientID)
	if err != nil {
		return err
	}
	cur, err := s.repo.GetInClient(ctx, clientID, userID)
	if err != nil {
		return err
	}
	next := cur
	if req.DisplayName != nil && norm(*req.DisplayName) != "" {
		next.DisplayName = norm(*req.DisplayName)
	}
	if req.Email != nil {
		next.Email = strings.ToLower(norm(*req.Email)) // "" = hapus
	}
	if req.NIP != nil {
		next.NIP = norm(*req.NIP)
	}
	if req.SimrsUserID != nil && norm(*req.SimrsUserID) != "" {
		next.SimrsUserID = norm(*req.SimrsUserID)
	}
	if req.Title != nil {
		next.Title = norm(*req.Title)
	}
	if req.Role != nil {
		if !hasRole(roles, *req.Role) {
			return ErrRoleInvalid
		}
		next.Role = *req.Role
	}
	if req.Active != nil {
		next.Active = *req.Active
	}
	// Akun lama tanpa email/NIP (login pakai nama pengguna) tetap bisa diubah hal lainnya.
	if req.Email != nil || req.NIP != nil {
		if err := checkIdentity(next.Email, next.NIP); err != nil {
			return err
		}
	}
	self := by.Type == auditlog.ActorUser && by.ID == userID.String()
	if self && (!next.Active || next.Role != cur.Role) {
		return ErrCannotModifySelf // tak boleh mengunci/menurunkan/menaikkan diri sendiri
	}
	// Pengelola pengguna = peran yang memegang user:manage. Setiap RS/platform wajib punya minimal satu yang aktif
	// (trigger database menjaga hal yang sama untuk request paralel).
	manages := func(code string) bool {
		for _, r := range roles {
			if r.Code == code {
				return r.Can(permUserManage)
			}
		}
		return false
	}
	if cur.Active && manages(cur.Role) && !(next.Active && manages(next.Role)) {
		others, err := s.repo.CountActiveManagers(ctx, clientID, userID)
		if err != nil {
			return err
		}
		if others == 0 {
			return ErrLastAdmin
		}
	}
	if err := s.repo.Update(ctx, next); err != nil {
		return err
	}
	var changed []string
	for name, diff := range map[string]bool{"display_name": next.DisplayName != cur.DisplayName, "email": next.Email != cur.Email, "nip": next.NIP != cur.NIP,
		"simrs_user_id": next.SimrsUserID != cur.SimrsUserID, "role": next.Role != cur.Role, "active": next.Active != cur.Active, "title": next.Title != cur.Title} {
		if diff {
			changed = append(changed, name)
		}
	}
	sort.Strings(changed)
	e := by.Entry("admin.user_updated")
	e.ClientID, e.Entity, e.EntityID = clientID, "users", userID.String()
	e.Before, e.After = map[string]any{}, map[string]any{"fields": changed}
	if next.Role != cur.Role {
		e.Before["role"], e.After["role"] = cur.Role, next.Role
	}
	if next.Active != cur.Active {
		e.Before["active"], e.After["active"] = cur.Active, next.Active
	}
	return s.audit.Record(ctx, nil, e)
}

func (s *service) ResetPassword(ctx context.Context, by auditlog.Actor, clientID, userID uuid.UUID, req ResetRequest) (ResetResponse, error) {
	if _, err := s.repo.GetInClient(ctx, clientID, userID); err != nil {
		return ResetResponse{}, err
	}
	if by.Type == auditlog.ActorUser && by.ID == userID.String() {
		return ResetResponse{}, ErrUseProfile // kata sandi sendiri diganti lewat profil (wajib sandi lama)
	}
	pw, generated, err := resolvePassword(req.Password)
	if err != nil {
		return ResetResponse{}, err
	}
	hash, err := password.Hash(pw)
	if err != nil {
		return ResetResponse{}, err
	}
	// Admin mengetahui kata sandi ini: pemilik akun wajib menggantinya. Semua token lamanya mati dan kunci akun dibuka.
	if err := s.repo.SetPasswordHash(ctx, userID, hash, true); err != nil {
		return ResetResponse{}, err
	}
	// Reset langsung oleh admin sekaligus menuntaskan permintaan "lupa kata sandi" pengguna itu yang masih tertunda.
	if actor, err := actorUUID(by); err == nil {
		if err := s.repo.ClosePendingReset(ctx, userID, actor, s.now()); err != nil {
			return ResetResponse{}, err
		}
	}
	e := by.Entry("admin.password_reset")
	e.ClientID, e.Entity, e.EntityID = clientID, "users", userID.String()
	if err := s.audit.Record(ctx, nil, e); err != nil {
		return ResetResponse{}, err
	}
	out := ResetResponse{OK: true}
	if generated {
		out.TemporaryPassword = pw
	}
	return out, nil
}

func (s *service) Me(ctx context.Context, userID uuid.UUID, scoped bool, permissions []string) (MeResponse, error) {
	m, err := s.repo.Me(ctx, userID)
	if err != nil {
		return MeResponse{}, err
	}
	if permissions == nil {
		permissions = []string{}
	}
	return MeResponse{Permissions: permissions, ID: m.ID, DisplayName: m.DisplayName, Username: m.Username, Client: m.ClientName, Scoped: scoped, Email: m.Email, NIP: m.NIP,
		Role: m.Role, RoleLabel: m.RoleLabel, SimrsUserID: m.SimrsUserID, Title: m.Title, LastLoginAt: m.LastLoginAt, ConsentText: m.ConsentText,
		MustChangePassword: m.MustChangePassword && !scoped}, nil
}

// ChangePassword: ganti kata sandi sendiri; wajib kata sandi saat ini (token yang bocor saja tidak cukup).
// Semua token login pengguna, termasuk yang dipakai request ini, tidak berlaku lagi: klien harus login ulang.
func (s *service) ChangePassword(ctx context.Context, by auditlog.Actor, userID uuid.UUID, req ChangePasswordRequest) error {
	if s.limiter != nil && !s.limiter.Allow("pw:"+userID.String(), 5) {
		return ErrRateLimited
	}
	acc, err := s.repo.Get(ctx, userID)
	if err != nil {
		return err
	}
	ok, err := password.Verify(req.CurrentPassword, acc.PasswordHash)
	if err != nil {
		return fmt.Errorf("users: verifikasi password: %w", err)
	}
	if !ok {
		return ErrWrongPassword
	}
	if len(req.NewPassword) < password.MinLen {
		return ErrPasswordTooShort
	}
	if req.NewPassword == req.CurrentPassword {
		return ErrPasswordUnchanged
	}
	hash, err := password.Hash(req.NewPassword)
	if err != nil {
		return err
	}
	if err := s.repo.SetPasswordHash(ctx, userID, hash, false); err != nil {
		return err
	}
	e := by.Entry("user.password_changed")
	e.Entity, e.EntityID = "users", userID.String()
	return s.audit.Record(ctx, nil, e)
}

func (s *service) EnsureHospital(ctx context.Context, id uuid.UUID) error {
	ok, err := s.repo.HospitalExists(ctx, id)
	if err != nil {
		return err
	}
	if !ok {
		return ErrHospitalNotFound
	}
	return nil
}

func (s *service) RoleCatalog(ctx context.Context) ([]Role, error) { return s.repo.RoleCatalog(ctx) }

func (s *service) FindForLogin(ctx context.Context, ident, clientName string) ([]identity.Account, error) {
	return s.repo.FindForLogin(ctx, ident, clientName)
}

func (s *service) AccountForToken(ctx context.Context, id, jti uuid.UUID) (identity.Account, bool, error) {
	return s.repo.GetForToken(ctx, id, jti)
}

func (s *service) RecordLoginSuccess(ctx context.Context, id uuid.UUID, at time.Time) error {
	return s.repo.RecordLogin(ctx, id, at)
}

func (s *service) RecordLoginFailure(ctx context.Context, id uuid.UUID, max int, lock time.Duration, at time.Time) (*time.Time, error) {
	return s.repo.RecordLoginFailure(ctx, id, max, lock, at)
}

func (s *service) RevokeToken(ctx context.Context, userID, jti uuid.UUID, expiresAt time.Time) error {
	return s.repo.RevokeToken(ctx, userID, jti, expiresAt)
}

func (s *service) UpsertSimrsUser(ctx context.Context, clientID uuid.UUID, simrsUserID, displayName string) (uuid.UUID, error) {
	return s.repo.UpsertSimrsUser(ctx, clientID, norm(simrsUserID), norm(displayName))
}

func hasRole(roles []Role, code string) bool {
	for _, r := range roles {
		if r.Code == code {
			return true
		}
	}
	return false
}
