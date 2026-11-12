DROP TABLE account.revoked_token;
ALTER TABLE account.users
    DROP CONSTRAINT users_failed_logins_check,
    DROP CONSTRAINT users_token_version_check,
    DROP COLUMN locked_until,
    DROP COLUMN failed_logins,
    DROP COLUMN must_change_password,
    DROP COLUMN token_version;
