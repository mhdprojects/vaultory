-- Penanda bahwa password sudah diganti dari default. 0 = wajib ganti saat login.
ALTER TABLE users ADD COLUMN password_changed INTEGER NOT NULL DEFAULT 0;
