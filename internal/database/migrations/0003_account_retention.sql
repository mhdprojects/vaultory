-- Retensi per storage account: backup di akun ini yang lebih tua dari N hari dihapus otomatis
-- (objek terbaru per job selalu disisakan). 0 = nonaktif (tidak pernah dihapus). Default 7 hari.
ALTER TABLE storage_accounts ADD COLUMN retention_days INTEGER NOT NULL DEFAULT 7 CHECK (retention_days BETWEEN 0 AND 36500);
