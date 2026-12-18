package domain

import "time"

// TimeLayout: UTC, lebar tetap, sehingga urutan string = urutan waktu (aman untuk perbandingan SQL).
const TimeLayout = "2006-01-02T15:04:05Z"

func FormatTime(t time.Time) string { return t.UTC().Format(TimeLayout) }

func ParseTime(s string) (time.Time, error) { return time.Parse(TimeLayout, s) }
