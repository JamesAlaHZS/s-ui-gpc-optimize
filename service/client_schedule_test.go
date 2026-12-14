package service

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/alireza0/s-ui/database/model"
)

func TestMonthlyResetArmsAndKeepsCalendarBoundary(t *testing.T) {
	db := clientTestDB(t)
	s := &ClientService{}
	now := time.Date(2026, time.November, 21, 6, 0, 0, 0, time.UTC)
	client := createClient(t, db, &model.Client{
		Name: "monthly", Enable: true, AutoReset: true, ResetDays: 1, Up: 123,
		NextReset: now.Unix() + 86400,
	})
	client.ResetMonthlyTime, client.ResetTimezone = "00:00", "Asia/Shanghai"
	if err := s.prepareClientReset(db, client, true, now, clientResetUpdate{}); err != nil {
		t.Fatal(err)
	}
	december := time.Date(2026, time.November, 30, 16, 0, 0, 0, time.UTC)
	if client.NextReset != december.Unix() || client.Up != 123 {
		t.Fatalf("arming reset changed the usage or selected the wrong boundary: %+v", client)
	}
	if err := db.Save(client).Error; err != nil {
		t.Fatal(err)
	}
	client.NextReset = 0 // An open panel can send a stale timestamp.
	if err := s.prepareClientReset(db, client, true, december.Add(time.Hour), clientResetUpdate{}); err != nil {
		t.Fatal(err)
	}
	if client.NextReset != december.Unix() {
		t.Fatal("an unrelated edit must preserve a due monthly reset")
	}
	if _, err := s.ResetClients(db, december.Unix()); err != nil {
		t.Fatal(err)
	}
	next := time.Date(2026, time.December, 31, 16, 0, 0, 0, time.UTC).Unix()
	got := reload(t, db, client.Id)
	if got.NextReset != next || got.Up != 0 || got.TotalUp != 123 {
		t.Fatalf("unexpected result after monthly reset: %+v", got)
	}
}

func TestMonthlyResetUsesSelectedZoneOffset(t *testing.T) {
	now := time.Date(2026, time.March, 1, 9, 30, 0, 0, time.UTC)
	got, err := nextMonthlyReset(now, "01:30", "America/Los_Angeles")
	want := time.Date(2026, time.April, 1, 8, 30, 0, 0, time.UTC)
	if err != nil || !got.Equal(want) {
		t.Fatalf("next reset = %v (%v), want %v", got, err, want)
	}
}

func TestManualResetTakesPrecedenceAndResumesMonthly(t *testing.T) {
	db := clientTestDB(t)
	s := &ClientService{}
	monthly := time.Date(2026, time.December, 1, 0, 0, 0, 0, time.UTC)
	manual := monthly.Add(4 * 24 * time.Hour)
	client := createClient(t, db, &model.Client{
		Name: "monthly-override", Enable: true, AutoReset: true, Up: 123,
		NextReset: monthly.Unix(), ResetMonthlyTime: "00:00", ResetTimezone: "UTC",
		ManualResetAt: manual.Unix(),
	})
	if _, err := s.ResetClients(db, monthly.Unix()); err != nil {
		t.Fatal(err)
	}
	if got := reload(t, db, client.Id); got.Up != 123 || got.ManualResetAt != manual.Unix() {
		t.Fatalf("automatic reset interfered with the manual date: %+v", got)
	}
	if _, err := s.ResetClients(db, manual.Unix()); err != nil {
		t.Fatal(err)
	}
	next := monthly.AddDate(0, 1, 0).Unix()
	if got := reload(t, db, client.Id); got.Up != 0 || got.TotalUp != 123 || got.ManualResetAt != 0 || got.NextReset != next {
		t.Fatalf("manual reset did not resume the calendar schedule: %+v", got)
	}
}

func TestSaveAndConsumeManualResetWithoutAutomaticReset(t *testing.T) {
	db := clientTestDB(t)
	s := &ClientService{}
	client := createClient(t, db, &model.Client{Name: "one-time", Enable: true, Up: 123})
	manual := time.Now().Add(2 * time.Hour).Unix()
	save := func(override *int64) error {
		t.Helper()
		body, err := json.Marshal(struct {
			model.Client
			ManualResetAt *int64 `json:"manualResetAt,omitempty"`
		}{*client, override})
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.Save(db, "edit", body, "localhost")
		return err
	}
	if err := save(&manual); err != nil {
		t.Fatal(err)
	}
	if err := save(nil); err != nil {
		t.Fatal(err)
	}
	if got := reload(t, db, client.Id); got.ManualResetAt != manual || got.Up != 123 {
		t.Fatalf("an unrelated edit changed a saved manual reset: %+v", got)
	}
	zero, past := int64(0), time.Now().Add(-time.Hour).Unix()
	if err := save(&past); err == nil {
		t.Fatal("accepted a reset date in the past")
	}
	if err := save(&zero); err != nil {
		t.Fatal(err)
	}
	if got := reload(t, db, client.Id); got.ManualResetAt != 0 || got.Up != 123 {
		t.Fatalf("clearing the date did not preserve usage: %+v", got)
	}
	if err := save(&manual); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ResetClients(db, manual); err != nil {
		t.Fatal(err)
	}
	if got := reload(t, db, client.Id); got.Up != 0 || got.TotalUp != 123 || got.ManualResetAt != 0 || got.AutoReset || got.NextReset != 0 {
		t.Fatalf("unexpected result after one-time reset: %+v", got)
	}
	if err := db.Model(client).Update("up", 45).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.ResetClients(db, manual+60); err != nil {
		t.Fatal(err)
	}
	if got := reload(t, db, client.Id); got.Up != 45 || got.TotalUp != 123 {
		t.Fatalf("one-time reset ran again: %+v", got)
	}
}

func TestMonthlyResetIsolatesInvalidSchedules(t *testing.T) {
	for _, delayed := range []bool{false, true} {
		t.Run(map[bool]string{false: "due", true: "delayed"}[delayed], func(t *testing.T) {
			db := clientTestDB(t)
			s := &ClientService{}
			due := time.Date(2026, 11, 30, 16, 0, 0, 0, time.UTC).Unix()
			bad := createClient(t, db, &model.Client{Name: "broken", Enable: true, AutoReset: true, DelayStart: delayed, ResetMonthlyTime: "00:00", ResetTimezone: "Invalid/Zone", NextReset: due, Up: 10})
			good := createClient(t, db, &model.Client{Name: "VPS2", Enable: true, AutoReset: true, ResetMonthlyTime: "00:00", ResetTimezone: "Asia/Shanghai", NextReset: due, Up: 123, Down: 456, TotalUp: 1, TotalDown: 2})
			if _, err := s.ResetClients(db, due+90); err != nil {
				t.Fatal(err)
			}
			got := reload(t, db, good.Id)
			if got.LastScheduledReset != due+90 || got.Up != 0 || got.Down != 0 || got.TotalUp != 124 || got.TotalDown != 458 || got.NextReset != time.Date(2026, 12, 31, 16, 0, 0, 0, time.UTC).Unix() {
				t.Fatalf("missed monthly reset: %+v", got)
			}
			if got := reload(t, db, bad.Id); got.Up != 10 || got.NextReset != due || got.DelayStart != delayed {
				t.Fatalf("invalid schedule modified: %+v", got)
			}
			if err := db.Model(good).Update("down", 12).Error; err != nil {
				t.Fatal(err)
			}
			if _, err := s.ResetClients(db, due+150); err != nil {
				t.Fatal(err)
			}
			if got := reload(t, db, good.Id); got.LastScheduledReset != due+90 || got.Down != 12 || got.TotalDown != 458 {
				t.Fatalf("repeat reset: %+v", got)
			}
		})
	}
}

func TestMonthlyResetCommitFailureRetries(t *testing.T) {
	db := clientTestDB(t)
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	pool.SetMaxOpenConns(1)
	s := &ClientService{}
	client := createClient(t, db, &model.Client{
		Name: "monthly", Enable: true, AutoReset: true, Up: 12, Down: 34, NextReset: 1,
		ResetMonthlyTime: "00:00", ResetTimezone: "Asia/Shanghai",
	})
	// Defer the constraint violation until COMMIT, after the usage and audit writes.
	for _, stmt := range []string{
		"PRAGMA foreign_keys = ON",
		"CREATE TABLE reset_guard (client_id INTEGER REFERENCES clients(id) DEFERRABLE INITIALLY DEFERRED)",
		"CREATE TRIGGER fail_reset AFTER INSERT ON changes BEGIN INSERT INTO reset_guard VALUES (-1); END",
	} {
		if err := db.Exec(stmt).Error; err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.DepleteClients(); err == nil {
		t.Fatal("lost commit failure")
	}
	if got := reload(t, db, client.Id); got.Up != 12 || got.Down != 34 || got.NextReset != 1 || got.LastScheduledReset != 0 {
		t.Fatalf("failed reset persisted: %+v", got)
	}
	if err := db.Exec("DROP TRIGGER fail_reset").Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.DepleteClients(); err != nil {
		t.Fatal(err)
	}
	got := reload(t, db, client.Id)
	if got.Up != 0 || got.Down != 0 || got.TotalUp != 12 || got.TotalDown != 34 || got.LastScheduledReset <= 1 || got.NextReset <= got.LastScheduledReset {
		t.Fatalf("retry failed: %+v", got)
	}
	body, err := json.Marshal(client)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Save(db, "edit", body, "localhost"); err != nil {
		t.Fatal(err)
	}
	if after := reload(t, db, client.Id); after.LastScheduledReset != got.LastScheduledReset || after.NextReset != got.NextReset {
		t.Fatalf("stale form changed schedule: %+v", after)
	}
}
