-- name: CreateUser :one
INSERT INTO users (id, email, name, password_hash, is_super_admin, must_change_password)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING *;

-- name: GetUser :one
SELECT * FROM users WHERE id = $1;

-- name: GetUserByEmail :one
SELECT * FROM users WHERE lower(email) = lower($1);

-- name: CountSuperAdmins :one
SELECT count(*) FROM users WHERE is_super_admin;
