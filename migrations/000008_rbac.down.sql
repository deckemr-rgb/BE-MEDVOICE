-- Peran buatan RS tidak punya padanan di skema lama: down ditolak selama masih ada, supaya pengguna tidak kehilangan peran.
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM account.role WHERE NOT is_system) THEN
        RAISE EXCEPTION 'masih ada peran buatan rumah sakit: pindahkan penggunanya ke peran bawaan dan hapus peran itu sebelum migrasi down.';
    END IF;
END
$$;
DROP TRIGGER role_permission_guard_last_manager ON account.role_permission;
DROP FUNCTION account.guard_manager_revoke();
DROP TRIGGER users_guard_last_manager ON account.users;
DROP FUNCTION account.guard_manager_change();
DROP FUNCTION account.assert_user_manager(uuid);
CREATE OR REPLACE FUNCTION account.users_role_scope() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE plat boolean; rscope text;
BEGIN
  SELECT is_platform INTO plat FROM tenant.client WHERE id = NEW.client_id;
  SELECT scope INTO rscope FROM account.role WHERE code = NEW.role;
  IF rscope IS DISTINCT FROM (CASE WHEN coalesce(plat, false) THEN 'platform' ELSE 'hospital' END) THEN
    RAISE EXCEPTION 'peran % tidak boleh dipakai di client ini', NEW.role
      USING ERRCODE = 'check_violation', CONSTRAINT = 'users_role_scope';
  END IF;
  RETURN NEW;
END
$$;
DROP TABLE account.role_permission;
DROP FUNCTION account.role_permission_scope();
DROP INDEX account.role_client_label_uq;
ALTER TABLE account.role
    DROP CONSTRAINT role_owner_check,
    DROP CONSTRAINT role_desc_check,
    DROP CONSTRAINT role_label_check,
    DROP CONSTRAINT role_code_check,
    DROP COLUMN created_at,
    DROP COLUMN is_system,
    DROP COLUMN client_id,
    ALTER COLUMN rank DROP DEFAULT,
    ADD CONSTRAINT role_rank_key UNIQUE (rank);
DROP TABLE account.permission;
