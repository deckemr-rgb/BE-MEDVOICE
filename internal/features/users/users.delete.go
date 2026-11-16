package users

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"medvoice-server/internal/pkg/apperror"
	"medvoice-server/internal/pkg/auditlog"
	"medvoice-server/internal/pkg/database"
	"medvoice-server/internal/pkg/middleware"
	"medvoice-server/internal/pkg/response"
)

// Menghapus akun hanya untuk merapikan akun yang SALAH DIBUAT (salah orang, dobel, salah RS) dan belum pernah dipakai.
// Akun yang sudah pernah login atau sudah punya jejak kerja (sesi, SOAP, kunjungan) tidak boleh dihapus, karena rekam
// medis dan log audit merujuk ke orangnya: akun seperti itu dinonaktifkan saja.

var ErrUserInUse = apperror.Conflict("USER_IN_USE", "akun sudah pernah dipakai atau punya riwayat kerja; nonaktifkan saja, jangan dihapus")

func (s *service) Delete(ctx context.Context, by auditlog.Actor, clientID, userID uuid.UUID) error {
	cur, err := s.repo.GetInClient(ctx, clientID, userID)
	if err != nil {
		return err
	}
	if by.ID == userID.String() {
		return ErrCannotModifySelf
	}
	if cur.LastLoginAt != nil {
		return ErrUserInUse
	}
	// Pengelola pengguna terakhir yang aktif (mis. admin pertama RS baru) tidak boleh hilang, walau belum pernah login.
	if cur.Active {
		roles, err := s.repo.RolesFor(ctx, nil, clientID)
		if err != nil {
			return err
		}
		for _, r := range roles {
			if r.Code != cur.Role || !slices.Contains(r.Permissions, middleware.PermUserManage) {
				continue
			}
			n, err := s.repo.CountActiveManagers(ctx, clientID, userID)
			if err != nil {
				return err
			}
			if n == 0 {
				return ErrLastAdmin
			}
		}
	}
	e := by.Entry("admin.user_deleted")
	e.ClientID, e.Entity, e.EntityID, e.Before = clientID, "users", userID.String(), map[string]any{"role": cur.Role, "active": cur.Active}
	return s.repo.DeleteUnused(ctx, clientID, userID, s.recorder(ctx, e))
}

// DeleteUnused menghapus akun yang belum pernah login. Rujukan dari data lain (sesi, SOAP, kunjungan) menolak
// penghapusan lewat foreign key; itu dilaporkan sebagai ErrUserInUse. Audit ditulis pada transaksi yang sama.
func (r *repository) DeleteUnused(ctx context.Context, clientID, id uuid.UUID, record func(db database.DBTX) error) error {
	err := database.WithTx(ctx, r.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM account.users WHERE id = $1 AND client_id = $2 AND last_login_at IS NULL`, id, clientID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrUserInUse // login terjadi di antara pemeriksaan dan penghapusan
		}
		return record(tx)
	})
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23503" {
		return ErrUserInUse
	}
	return err
}

// Delete godoc
//
//	@Summary		Hapus akun yang salah dibuat
//	@Description	Hanya untuk akun yang belum pernah login dan belum punya riwayat kerja (sesi, SOAP, kunjungan). Selain itu
//	@Description	409 USER_IN_USE: nonaktifkan akunnya. Tidak bisa menghapus akun sendiri (409 USER_CANNOT_MODIFY_SELF) atau
//	@Description	pengelola pengguna aktif terakhir (409 USER_LAST_ADMIN).
//	@Tags			users
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		string	true	"ID pengguna (UUID)"
//	@Success		200	{object}	response.Envelope{data=map[string]bool}
//	@Failure		404	{object}	response.Envelope{error=response.ErrorBody}
//	@Failure		409	{object}	response.Envelope{error=response.ErrorBody}
//	@Router			/api/v1/admin/users/{id} [delete]
func (h *Handler) Delete(c *gin.Context) {
	cid, ok := h.targetClient(c)
	if !ok {
		return
	}
	uid, ok := userParam(c)
	if !ok {
		return
	}
	p, _ := middleware.PrincipalFrom(c)
	if err := h.svc.Delete(c.Request.Context(), actorOf(p), cid, uid); err != nil {
		response.Error(c, err)
		return
	}
	response.JSON(c, http.StatusOK, gin.H{"ok": true})
}

// PlatformDelete godoc
//
//	@Summary	Hapus akun yang salah dibuat di sebuah RS
//	@Tags		platform
//	@Produce	json
//	@Security	BearerAuth
//	@Param		hid	path		string	true	"ID rumah sakit (UUID)"
//	@Param		id	path		string	true	"ID pengguna (UUID)"
//	@Success	200	{object}	response.Envelope{data=map[string]bool}
//	@Failure	409	{object}	response.Envelope{error=response.ErrorBody}
//	@Router		/api/v1/platform/hospitals/{hid}/users/{id} [delete]
func (h *Handler) PlatformDelete(c *gin.Context) { h.Delete(c) }
