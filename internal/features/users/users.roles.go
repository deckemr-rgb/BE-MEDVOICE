package users

import (
	"context"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"medvoice-server/internal/pkg/apperror"
	"medvoice-server/internal/pkg/auditlog"
	"medvoice-server/internal/pkg/database"
	"medvoice-server/internal/pkg/middleware"
	"medvoice-server/internal/pkg/response"
)

// Sub-area peran & izin. Rute memeriksa izin; peran hanyalah kumpulan izin. Peran sistem (dokter, admin, superadmin)
// tidak bisa diubah. Tiap rumah sakit boleh membuat peran sendiri dari izin ber-scope 'hospital' (mis. perawat yang
// boleh merekam tetapi tidak menyetujui, atau auditor yang hanya membaca log audit). Satu pengguna satu peran.

var (
	ErrRoleNotFound      = apperror.NotFound("ROLE_NOT_FOUND", "peran tidak ditemukan")
	ErrRoleSystem        = apperror.Conflict("ROLE_SYSTEM_LOCKED", "peran bawaan tidak dapat diubah atau dihapus")
	ErrRoleInUse         = apperror.Conflict("ROLE_IN_USE", "peran masih dipakai pengguna; pindahkan mereka ke peran lain terlebih dahulu")
	ErrRoleLabelTaken    = apperror.Conflict("ROLE_LABEL_TAKEN", "nama peran sudah dipakai di rumah sakit ini")
	ErrRoleLabelInvalid  = apperror.Invalid("ROLE_LABEL_INVALID", "nama peran wajib diisi (maksimal 60 karakter)")
	ErrRoleDescInvalid   = apperror.Invalid("ROLE_DESCRIPTION_INVALID", "keterangan peran maksimal 300 karakter")
	ErrPermissionInvalid = apperror.Invalid("ROLE_PERMISSION_INVALID", "izin tidak dikenal atau tidak berlaku untuk rumah sakit")
	ErrRoleNameInvalid   = apperror.Invalid("ROLE_NAME_INVALID", "kode role: huruf kecil, angka, atau garis bawah, diawali huruf (2-40 karakter)")
	ErrRoleNameTaken     = apperror.Conflict("ROLE_NAME_TAKEN", "kode role sudah dipakai di rumah sakit ini")
	ErrRoleEscalation    = apperror.Forbidden("ROLE_ESCALATION", "anda tidak dapat memberikan izin administratif yang tidak anda miliki")
)

// Permission adalah baris tabel account.permission.
type Permission struct {
	Code        string `json:"code" example:"soap:approve"`
	Scope       string `json:"scope" enums:"hospital,platform"`
	Label       string `json:"label"`
	Description string `json:"description"`
}

// RoleRequest: role baru. Seperti di SIMRS, role biasanya dibuat tanpa izin lalu izinnya diatur setelah tersimpan.
type RoleRequest struct {
	// Name: kode role (huruf kecil, angka, garis bawah; diawali huruf). Tidak bisa diubah setelah dibuat.
	Name string `json:"name" binding:"required,max=40" example:"perawat_igd"`
	// Label: nama tampilan; kosong = memakai kode role.
	Label       string `json:"label" binding:"max=60" example:"Perawat IGD"`
	Description string `json:"description" binding:"max=300"`
	// Permissions opsional; kosong = role tanpa izin (diatur kemudian lewat PUT).
	Permissions []string `json:"permissions" example:"queue:view,session:record"`
}

// RolePatch: hanya field yang dikirim yang berubah. permissions menggantikan seluruh daftar izin peran.
type RolePatch struct {
	Label       *string   `json:"label" binding:"omitempty,max=60"`
	Description *string   `json:"description" binding:"omitempty,max=300"`
	Permissions *[]string `json:"permissions"`
}

type RoleListResponse struct {
	// Roles: peran yang bisa dipasang pada pengguna client ini (bawaan lebih dulu, lalu buatan RS).
	Roles []Role `json:"roles"`
	// Permissions: katalog izin yang bisa dipilih untuk peran buatan RS, urut tampil.
	Permissions []Permission `json:"permissions"`
	// CanManage: pemanggil memegang role:manage (boleh membuat/mengubah peran).
	CanManage bool `json:"can_manage"`
}

// ---- service

// recorder membungkus satu entri audit agar ditulis repository pada transaksi yang sama dengan perubahannya.
func (s *service) recorder(ctx context.Context, e auditlog.Entry) func(db database.DBTX) error {
	return func(db database.DBTX) error { return s.audit.Record(ctx, db, e) }
}

func (s *service) ListRoles(ctx context.Context, clientID uuid.UUID) ([]Role, []Permission, error) {
	roles, err := s.repo.RolesFor(ctx, nil, clientID)
	if err != nil {
		return nil, nil, err
	}
	perms, err := s.repo.HospitalPermissions(ctx)
	if err != nil {
		return nil, nil, err
	}
	return roles, perms, nil
}

// RolePermissions mengembalikan izin sebuah peran yang sah untuk client ini (dipakai untuk mencegah eskalasi hak akses
// saat memasang peran pada pengguna).
func (s *service) RolePermissions(ctx context.Context, clientID uuid.UUID, code string) ([]string, error) {
	roles, err := s.repo.RolesFor(ctx, nil, clientID)
	if err != nil {
		return nil, err
	}
	if len(roles) == 0 {
		return nil, ErrHospitalNotFound
	}
	if code = norm(code); code == "" {
		return roles[0].Permissions, nil // peran bawaan terendah
	}
	for _, r := range roles {
		if r.Code == code {
			return r.Permissions, nil
		}
	}
	return nil, ErrRoleInvalid
}

var roleNameRe = regexp.MustCompile(`^[a-z][a-z0-9_]{1,39}$`)

// checkPermissions menormalkan daftar izin: dikenal, ber-scope hospital, tanpa duplikat. Boleh kosong (role tanpa izin).
func (s *service) checkPermissions(ctx context.Context, in []string) ([]string, error) {
	catalog, err := s.repo.HospitalPermissions(ctx)
	if err != nil {
		return nil, err
	}
	known := map[string]bool{}
	for _, p := range catalog {
		known[p.Code] = true
	}
	out := make([]string, 0, len(in))
	for _, p := range in {
		p = strings.ToLower(norm(p))
		if !known[p] {
			return nil, ErrPermissionInvalid
		}
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return out, nil
}

func checkRoleText(label, desc string) error {
	if label == "" || len(label) > 60 {
		return ErrRoleLabelInvalid
	}
	if len(desc) > 300 {
		return ErrRoleDescInvalid
	}
	return nil
}

func (s *service) CreateRole(ctx context.Context, by auditlog.Actor, clientID uuid.UUID, req RoleRequest) (Role, error) {
	name, label, desc := strings.ToLower(norm(req.Name)), norm(req.Label), norm(req.Description)
	if !roleNameRe.MatchString(name) {
		return Role{}, ErrRoleNameInvalid
	}
	if label == "" {
		label = name // seperti di SIMRS: nama tampilan kosong memakai kode role
	}
	if err := checkRoleText(label, desc); err != nil {
		return Role{}, err
	}
	// Kode peran bawaan (dokter, admin, superadmin) tidak boleh dipakai ulang: membingungkan saat memilih peran.
	existing, err := s.repo.RolesFor(ctx, nil, clientID)
	if err != nil {
		return Role{}, err
	}
	for _, r := range existing {
		if r.Name == name {
			return Role{}, ErrRoleNameTaken
		}
	}
	perms, err := s.checkPermissions(ctx, req.Permissions)
	if err != nil {
		return Role{}, err
	}
	r := Role{Code: "r-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:10], Name: name, Label: label, Scope: "hospital", Description: desc, Permissions: perms}
	e := by.Entry("admin.role_created")
	e.ClientID, e.Entity, e.EntityID, e.After = clientID, "role", r.Code, map[string]any{"permissions": perms}
	if err := s.repo.CreateRole(ctx, clientID, r, s.recorder(ctx, e)); err != nil {
		return Role{}, err
	}
	return r, nil
}

func (s *service) UpdateRole(ctx context.Context, by auditlog.Actor, clientID uuid.UUID, code string, req RolePatch) (Role, error) {
	cur, err := s.repo.GetRole(ctx, clientID, norm(code))
	if err != nil {
		return Role{}, err
	}
	if cur.IsSystem {
		return Role{}, ErrRoleSystem
	}
	next := cur
	if req.Label != nil {
		next.Label = norm(*req.Label)
	}
	if req.Description != nil {
		next.Description = norm(*req.Description)
	}
	if err := checkRoleText(next.Label, next.Description); err != nil {
		return Role{}, err
	}
	if req.Permissions != nil {
		if next.Permissions, err = s.checkPermissions(ctx, *req.Permissions); err != nil {
			return Role{}, err
		}
	}
	e := by.Entry("admin.role_updated")
	e.ClientID, e.Entity, e.EntityID = clientID, "role", cur.Code
	e.Before, e.After = map[string]any{"permissions": cur.Permissions}, map[string]any{"permissions": next.Permissions}
	if err := s.repo.UpdateRole(ctx, clientID, next, req.Permissions != nil, s.recorder(ctx, e)); err != nil {
		return Role{}, err
	}
	return next, nil
}

func (s *service) DeleteRole(ctx context.Context, by auditlog.Actor, clientID uuid.UUID, code string) error {
	cur, err := s.repo.GetRole(ctx, clientID, norm(code))
	if err != nil {
		return err
	}
	if cur.IsSystem {
		return ErrRoleSystem
	}
	e := by.Entry("admin.role_deleted")
	e.ClientID, e.Entity, e.EntityID = clientID, "role", cur.Code
	return s.repo.DeleteRole(ctx, clientID, cur.Code, s.recorder(ctx, e))
}

// ---- handler

// unknownPermission: ada kode izin yang bukan izin MedVoice sama sekali. Itu salah ketik pada input (400), berbeda dari
// izin sungguhan yang tidak boleh diberikan pemanggil (403 ROLE_ESCALATION).
func unknownPermission(perms []string) bool {
	for _, p := range perms {
		p = strings.ToLower(norm(p))
		if !slices.Contains(middleware.HospitalPermissions, p) && p != middleware.PermHospitalManage && p != middleware.PermSystemRead {
			return true
		}
	}
	return false
}

// ListRoles godoc
//
//	@Summary		Daftar peran dan katalog izin
//	@Description	Peran yang bisa dipasang pada pengguna rumah sakit ini: peran bawaan (dokter, admin) dan peran buatan RS,
//	@Description	masing-masing dengan izinnya dan jumlah penggunanya. `permissions` adalah katalog izin untuk peran buatan.
//	@Description	Superadmin yang bekerja di dalam RS juga menerima role-nya sendiri (`scope: platform`, terkunci) di urutan pertama.
//	@Tags			roles
//	@Produce		json
//	@Security		BearerAuth
//	@Success		200	{object}	response.Envelope{data=RoleListResponse}
//	@Failure		403	{object}	response.Envelope{error=response.ErrorBody}
//	@Router			/api/v1/admin/roles [get]
func (h *Handler) ListRoles(c *gin.Context) {
	cid, ok := h.targetClient(c)
	if !ok {
		return
	}
	p, _ := middleware.PrincipalFrom(c)
	roles, perms, err := h.svc.ListRoles(c.Request.Context(), cid)
	if err != nil {
		response.Error(c, err)
		return
	}
	// Pengelola platform yang bekerja di dalam RS ikut melihat role-nya sendiri (terkunci), dengan izin efektifnya di RS
	// ini, supaya jelas ia memakai role apa. Role itu tetap tidak bisa dipasang pada pengguna rumah sakit.
	if p.ActingInHospital {
		catalog, err := h.svc.RoleCatalog(c.Request.Context())
		if err != nil {
			response.Error(c, err)
			return
		}
		for _, r := range catalog {
			if r.Code == p.Role {
				r.Permissions = append([]string{}, p.Permissions...)
				roles = append([]Role{r}, roles...)
				break
			}
		}
	}
	// Peran RS sendiri: butuh role:manage. Lewat pintu platform (:hid): pengelola platform boleh mengelola peran RS itu.
	manage := p.Can(middleware.PermRoleManage)
	if c.Param("hid") != "" {
		manage = p.Can(middleware.PermHospitalManage)
	}
	response.JSON(c, http.StatusOK, RoleListResponse{Roles: roles, Permissions: perms, CanManage: manage})
}

// CreateRole godoc
//
//	@Summary		Buat peran rumah sakit
//	@Description	Role baru dengan kode (`name`, tidak bisa diubah) dan nama tampilan. Biasanya dibuat tanpa izin, lalu izinnya
//	@Description	diatur lewat PUT /admin/roles/{code}. Izin administratif (mis. user:manage, audit:read) hanya bisa diberikan
//	@Description	oleh orang yang memegangnya sendiri (403 ROLE_ESCALATION); izin klinis bebas diberikan.
//	@Tags			roles
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			body	body		RoleRequest	true	"Peran"
//	@Success		201		{object}	response.Envelope{data=Role}
//	@Failure		400		{object}	response.Envelope{error=response.ErrorBody}
//	@Failure		403		{object}	response.Envelope{error=response.ErrorBody}
//	@Failure		409		{object}	response.Envelope{error=response.ErrorBody}	"ROLE_NAME_TAKEN atau ROLE_LABEL_TAKEN"
//	@Router			/api/v1/admin/roles [post]
func (h *Handler) CreateRole(c *gin.Context) {
	var req RoleRequest
	if !bindJSON(c, &req) {
		return
	}
	cid, ok := h.targetClient(c)
	if !ok {
		return
	}
	p, _ := middleware.PrincipalFrom(c)
	if unknownPermission(req.Permissions) {
		response.Error(c, ErrPermissionInvalid)
		return
	}
	if !p.CanGrant(req.Permissions) {
		response.Error(c, ErrRoleEscalation)
		return
	}
	out, err := h.svc.CreateRole(c.Request.Context(), actorOf(p), cid, req)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusCreated, out)
}

// UpdateRole godoc
//
//	@Summary		Ubah peran rumah sakit
//	@Description	Hanya peran buatan RS; peran bawaan terkunci (409 ROLE_SYSTEM_LOCKED). `permissions` menggantikan seluruh
//	@Description	izin peran dan langsung berlaku untuk semua penggunanya. Mencabut user:manage ditolak (409 USER_LAST_ADMIN)
//	@Description	bila itu membuat rumah sakit tanpa pengelola pengguna aktif.
//	@Tags			roles
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			code	path		string		true	"Kode peran"
//	@Param			body	body		RolePatch	true	"Perubahan"
//	@Success		200		{object}	response.Envelope{data=Role}
//	@Failure		400		{object}	response.Envelope{error=response.ErrorBody}
//	@Failure		403		{object}	response.Envelope{error=response.ErrorBody}
//	@Failure		404		{object}	response.Envelope{error=response.ErrorBody}
//	@Failure		409		{object}	response.Envelope{error=response.ErrorBody}
//	@Router			/api/v1/admin/roles/{code} [put]
func (h *Handler) UpdateRole(c *gin.Context) {
	var req RolePatch
	if !bindJSON(c, &req) {
		return
	}
	cid, ok := h.targetClient(c)
	if !ok {
		return
	}
	p, _ := middleware.PrincipalFrom(c)
	if req.Permissions != nil && unknownPermission(*req.Permissions) {
		response.Error(c, ErrPermissionInvalid)
		return
	}
	if req.Permissions != nil && !p.CanGrant(*req.Permissions) {
		response.Error(c, ErrRoleEscalation)
		return
	}
	out, err := h.svc.UpdateRole(c.Request.Context(), actorOf(p), cid, c.Param("code"), req)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusOK, out)
}

// DeleteRole godoc
//
//	@Summary		Hapus peran rumah sakit
//	@Description	Hanya peran buatan RS yang tidak sedang dipakai pengguna (409 ROLE_IN_USE bila masih dipakai).
//	@Tags			roles
//	@Produce		json
//	@Security		BearerAuth
//	@Param			code	path		string	true	"Kode peran"
//	@Success		200		{object}	response.Envelope{data=map[string]bool}
//	@Failure		404		{object}	response.Envelope{error=response.ErrorBody}
//	@Failure		409		{object}	response.Envelope{error=response.ErrorBody}
//	@Router			/api/v1/admin/roles/{code} [delete]
func (h *Handler) DeleteRole(c *gin.Context) {
	cid, ok := h.targetClient(c)
	if !ok {
		return
	}
	p, _ := middleware.PrincipalFrom(c)
	if err := h.svc.DeleteRole(c.Request.Context(), actorOf(p), cid, c.Param("code")); err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusOK, gin.H{"ok": true})
}

// grantable memeriksa pemasangan peran pada pengguna: pemanggil tidak boleh memberi izin administratif yang tidak ia miliki.
func (h *Handler) grantable(c *gin.Context, clientID uuid.UUID, role string) bool {
	perms, err := h.svc.RolePermissions(c.Request.Context(), clientID, role)
	if err != nil {
		response.Error(c, err)
		return false
	}
	if p, _ := middleware.PrincipalFrom(c); !p.CanGrant(perms) {
		response.Error(c, ErrRoleEscalation)
		return false
	}
	return true
}
