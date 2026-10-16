-- +goose Up
ALTER TABLE oidc_email_verifications
    ADD COLUMN return_to text NOT NULL DEFAULT '/';

-- +goose Down
ALTER TABLE oidc_email_verifications
    DROP COLUMN return_to;
