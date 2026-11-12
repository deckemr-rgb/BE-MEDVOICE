package users

import "github.com/gin-gonic/gin"

// Pintu superadmin: pengelolaan pengguna RS mana pun lewat /platform/hospitals/{hid}/users. Logika dan aturan keamanannya
// sama persis dengan pintu admin RS (/admin/users); handler di sini hanya meneruskan, dan ada supaya setiap rute
// platform punya dokumentasi OpenAPI sendiri dengan parameter {hid}.

// PlatformList godoc
//
//	@Summary		Daftar pengguna sebuah RS (superadmin)
//	@Description	Sama dengan GET /admin/users, untuk RS pilihan. Memuat `locked_until` dan `must_change_password` tiap pengguna.
//	@Tags			platform
//	@Produce		json
//	@Security		BearerAuth
//	@Param			hid	path		string	true	"ID rumah sakit (UUID)"
//	@Param			q	query		string	false	"cari nama/email/NIP/username"
//	@Success		200	{object}	response.Envelope{data=ListResponse}
//	@Failure		403	{object}	response.Envelope{error=response.ErrorBody}
//	@Failure		404	{object}	response.Envelope{error=response.ErrorBody}	"HOSPITAL_NOT_FOUND"
//	@Router			/api/v1/platform/hospitals/{hid}/users [get]
func (h *Handler) PlatformList(c *gin.Context) { h.List(c) }

// PlatformCreate godoc
//
//	@Summary		Buat pengguna di sebuah RS (superadmin)
//	@Description	Sama dengan POST /admin/users. Kata sandi kosong dibuat acak dan ditampilkan SEKALI; pengguna wajib menggantinya saat login pertama.
//	@Tags			platform
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			hid		path		string			true	"ID rumah sakit (UUID)"
//	@Param			body	body		CreateRequest	true	"Pengguna"
//	@Success		201		{object}	response.Envelope{data=CreatedResponse}
//	@Failure		400		{object}	response.Envelope{error=response.ErrorBody}
//	@Failure		404		{object}	response.Envelope{error=response.ErrorBody}
//	@Failure		409		{object}	response.Envelope{error=response.ErrorBody}
//	@Router			/api/v1/platform/hospitals/{hid}/users [post]
func (h *Handler) PlatformCreate(c *gin.Context) { h.Create(c) }

// PlatformGet godoc
//
//	@Summary	Detail pengguna sebuah RS (superadmin)
//	@Tags		platform
//	@Produce	json
//	@Security	BearerAuth
//	@Param		hid	path		string	true	"ID rumah sakit (UUID)"
//	@Param		id	path		string	true	"ID pengguna (UUID)"
//	@Success	200	{object}	response.Envelope{data=UserResponse}
//	@Failure	404	{object}	response.Envelope{error=response.ErrorBody}
//	@Router		/api/v1/platform/hospitals/{hid}/users/{id} [get]
func (h *Handler) PlatformGet(c *gin.Context) { h.Get(c) }

// PlatformUpdate godoc
//
//	@Summary		Ubah pengguna sebuah RS (superadmin)
//	@Description	Sama dengan PUT /admin/users/{id}: hanya field yang dikirim yang berubah; pengelola aktif terakhir RS tidak dapat diturunkan atau dinonaktifkan.
//	@Tags			platform
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			hid		path		string			true	"ID rumah sakit (UUID)"
//	@Param			id		path		string			true	"ID pengguna (UUID)"
//	@Param			body	body		UpdateRequest	true	"Perubahan"
//	@Success		200		{object}	response.Envelope{data=map[string]bool}
//	@Failure		404		{object}	response.Envelope{error=response.ErrorBody}
//	@Failure		409		{object}	response.Envelope{error=response.ErrorBody}
//	@Router			/api/v1/platform/hospitals/{hid}/users/{id} [put]
func (h *Handler) PlatformUpdate(c *gin.Context) { h.Update(c) }

// PlatformResetPassword godoc
//
//	@Summary		Atur ulang kata sandi pengguna sebuah RS (superadmin)
//	@Description	Sama dengan POST /admin/users/{id}/reset-password: semua sesi login pengguna berakhir, kunci akun dibuka, dan ia wajib mengganti kata sandi saat login.
//	@Tags			platform
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			hid		path		string			true	"ID rumah sakit (UUID)"
//	@Param			id		path		string			true	"ID pengguna (UUID)"
//	@Param			body	body		ResetRequest	true	"Kata sandi baru (opsional)"
//	@Success		200		{object}	response.Envelope{data=ResetResponse}
//	@Failure		404		{object}	response.Envelope{error=response.ErrorBody}
//	@Router			/api/v1/platform/hospitals/{hid}/users/{id}/reset-password [post]
func (h *Handler) PlatformResetPassword(c *gin.Context) { h.ResetPassword(c) }

// PlatformUnlock godoc
//
//	@Summary		Buka kunci akun pengguna sebuah RS (superadmin)
//	@Description	Membuka akun yang terkunci karena gagal login berulang tanpa mengubah kata sandinya.
//	@Tags			platform
//	@Produce		json
//	@Security		BearerAuth
//	@Param			hid	path		string	true	"ID rumah sakit (UUID)"
//	@Param			id	path		string	true	"ID pengguna (UUID)"
//	@Success		200	{object}	response.Envelope{data=map[string]bool}
//	@Failure		404	{object}	response.Envelope{error=response.ErrorBody}
//	@Router			/api/v1/platform/hospitals/{hid}/users/{id}/unlock [post]
func (h *Handler) PlatformUnlock(c *gin.Context) { h.Unlock(c) }

// PlatformListResetRequests godoc
//
//	@Summary		Daftar permintaan reset kata sandi sebuah RS (superadmin)
//	@Description	Bawaan hanya yang pending, terlama dulu.
//	@Tags			platform
//	@Produce		json
//	@Security		BearerAuth
//	@Param			hid		path		string	true	"ID rumah sakit (UUID)"
//	@Param			status	query		string	false	"pending (bawaan) | approved | rejected | all"
//	@Success		200		{object}	response.Envelope{data=ResetRequestListResponse}
//	@Failure		400		{object}	response.Envelope{error=response.ErrorBody}
//	@Failure		404		{object}	response.Envelope{error=response.ErrorBody}
//	@Router			/api/v1/platform/hospitals/{hid}/users/password-reset-requests [get]
func (h *Handler) PlatformListResetRequests(c *gin.Context) { h.ListResetRequests(c) }

// PlatformApproveResetRequest godoc
//
//	@Summary		Setujui permintaan reset kata sandi sebuah RS (superadmin)
//	@Description	Kata sandi sementara acak tampil SEKALI di respons. Permintaan lebih dari 24 jam ditolak (409 USER_RESET_REQUEST_EXPIRED).
//	@Tags			platform
//	@Produce		json
//	@Security		BearerAuth
//	@Param			hid	path		string	true	"ID rumah sakit (UUID)"
//	@Param			rid	path		string	true	"ID permintaan (UUID)"
//	@Success		200	{object}	response.Envelope{data=ResetResponse}
//	@Failure		404	{object}	response.Envelope{error=response.ErrorBody}
//	@Failure		409	{object}	response.Envelope{error=response.ErrorBody}
//	@Router			/api/v1/platform/hospitals/{hid}/users/password-reset-requests/{rid}/approve [post]
func (h *Handler) PlatformApproveResetRequest(c *gin.Context) { h.ApproveResetRequest(c) }

// PlatformRejectResetRequest godoc
//
//	@Summary	Tolak permintaan reset kata sandi sebuah RS (superadmin)
//	@Tags		platform
//	@Accept		json
//	@Produce	json
//	@Security	BearerAuth
//	@Param		hid		path		string				true	"ID rumah sakit (UUID)"
//	@Param		rid		path		string				true	"ID permintaan (UUID)"
//	@Param		body	body		RejectResetRequest	true	"Alasan penolakan"
//	@Success	200		{object}	response.Envelope{data=map[string]bool}
//	@Failure	400		{object}	response.Envelope{error=response.ErrorBody}
//	@Failure	404		{object}	response.Envelope{error=response.ErrorBody}
//	@Failure	409		{object}	response.Envelope{error=response.ErrorBody}
//	@Router		/api/v1/platform/hospitals/{hid}/users/password-reset-requests/{rid}/reject [post]
func (h *Handler) PlatformRejectResetRequest(c *gin.Context) { h.RejectResetRequest(c) }

// PlatformListRoles godoc
//
//	@Summary		Daftar peran sebuah RS dan katalog izin (superadmin)
//	@Description	Sama dengan GET /admin/roles, untuk RS pilihan: peran bawaan dan peran buatan RS itu, dengan izin dan jumlah
//	@Description	penggunanya. `can_manage` true: pengelola platform boleh membuat dan mengubah peran RS tersebut.
//	@Tags			platform
//	@Produce		json
//	@Security		BearerAuth
//	@Param			hid	path		string	true	"ID rumah sakit (UUID)"
//	@Success		200	{object}	response.Envelope{data=RoleListResponse}
//	@Failure		404	{object}	response.Envelope{error=response.ErrorBody}
//	@Router			/api/v1/platform/hospitals/{hid}/roles [get]
func (h *Handler) PlatformListRoles(c *gin.Context) { h.ListRoles(c) }

// PlatformCreateRole godoc
//
//	@Summary	Buat peran di sebuah RS (superadmin)
//	@Tags		platform
//	@Accept		json
//	@Produce	json
//	@Security	BearerAuth
//	@Param		hid		path		string		true	"ID rumah sakit (UUID)"
//	@Param		body	body		RoleRequest	true	"Peran"
//	@Success	201		{object}	response.Envelope{data=Role}
//	@Failure	400		{object}	response.Envelope{error=response.ErrorBody}
//	@Failure	409		{object}	response.Envelope{error=response.ErrorBody}
//	@Router		/api/v1/platform/hospitals/{hid}/roles [post]
func (h *Handler) PlatformCreateRole(c *gin.Context) { h.CreateRole(c) }

// PlatformUpdateRole godoc
//
//	@Summary		Ubah peran sebuah RS (superadmin)
//	@Description	Hanya peran buatan RS; peran bawaan terkunci (409 ROLE_SYSTEM_LOCKED).
//	@Tags			platform
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			hid		path		string		true	"ID rumah sakit (UUID)"
//	@Param			code	path		string		true	"Kode peran"
//	@Param			body	body		RolePatch	true	"Perubahan"
//	@Success		200		{object}	response.Envelope{data=Role}
//	@Failure		404		{object}	response.Envelope{error=response.ErrorBody}
//	@Failure		409		{object}	response.Envelope{error=response.ErrorBody}
//	@Router			/api/v1/platform/hospitals/{hid}/roles/{code} [put]
func (h *Handler) PlatformUpdateRole(c *gin.Context) { h.UpdateRole(c) }

// PlatformDeleteRole godoc
//
//	@Summary	Hapus peran sebuah RS (superadmin)
//	@Tags		platform
//	@Produce	json
//	@Security	BearerAuth
//	@Param		hid		path		string	true	"ID rumah sakit (UUID)"
//	@Param		code	path		string	true	"Kode peran"
//	@Success	200		{object}	response.Envelope{data=map[string]bool}
//	@Failure	404		{object}	response.Envelope{error=response.ErrorBody}
//	@Failure	409		{object}	response.Envelope{error=response.ErrorBody}	"ROLE_IN_USE"
//	@Router		/api/v1/platform/hospitals/{hid}/roles/{code} [delete]
func (h *Handler) PlatformDeleteRole(c *gin.Context) { h.DeleteRole(c) }
