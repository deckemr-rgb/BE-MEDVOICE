DROP INDEX account.role_system_name_uq;
DROP INDEX account.role_client_name_uq;
ALTER TABLE account.role
    DROP CONSTRAINT role_name_check,
    DROP COLUMN name;
UPDATE account.role SET description = 'Pengelola platform: membuat dan mengatur rumah sakit serta penggunanya, melihat status sistem. Tidak punya akses data klinis.'
WHERE code = 'superadmin';
