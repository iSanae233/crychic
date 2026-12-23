// Copyright (C) 2026 Crychic Contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"crychic/internal/dbguard"
)

func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func TestAccountID(t *testing.T) {
	format := regexp.MustCompile("^[0-9a-f]{32}$")
	seen := map[string]bool{}
	for range 100 {
		id, err := NewAccountID()
		if err != nil || !format.MatchString(id) || seen[id] {
			t.Fatalf("generated ID %q, error %v", id, err)
		}
		seen[id] = true
	}
	for _, id := range []string{"a", "z0_9-", strings.Repeat("a", 64)} {
		if !ValidAccountID(id) {
			t.Errorf("rejected %q", id)
		}
	}
	for _, id := range []string{"", "..", "a/b", "A", "ä", strings.Repeat("a", 65)} {
		if ValidAccountID(id) {
			t.Errorf("accepted %q", id)
		}
	}
}

func accountFixture(t *testing.T) Dirs {
	return Dirs{Config: t.TempDir(), Data: t.TempDir(), Cache: t.TempDir(), Logs: t.TempDir()}
}

func TestAccountDirs(t *testing.T) {
	d := accountFixture(t)
	shared := d
	shared.Config = d.Data
	for _, base := range []Dirs{d, shared, {}} {
		got, err := AccountDirs(base, "abc")
		want := Dirs{}
		if base.Data != "" {
			want = Dirs{Config: filepath.Join(base.Config, "accounts", "abc"), Data: filepath.Join(base.Data, "accounts", "abc"), Cache: filepath.Join(base.Cache, "accounts", "abc"), Logs: base.Logs}
		}
		if err != nil || got != want {
			t.Fatalf("got %+v, %v; want %+v", got, err, want)
		}
	}
	if _, err := AccountDirs(d, "../other"); err == nil {
		t.Fatal("accepted traversal")
	}
}

func TestAccountRegistry(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "config")
	db := openTestDB(t, t.TempDir())
	a := AccountEntry{IsGuest: true, ID: "a", UserID: "@a:test", DisplayName: "Alice", HomeserverURL: "https://test", AvatarMXC: "mxc://test/a"}
	reg := AccountRegistry{Version: 9, ActiveAccountID: "gone", Accounts: []AccountEntry{{ID: ".."}, a, {ID: "a"}, {ID: "b"}}}
	if err := SaveAccountRegistry(t.Context(), db, reg); err != nil {
		t.Fatal(err)
	}
	got, found, err := LoadAccountRegistry(t.Context(), db, dir, nil)
	want := AccountRegistry{Version: 1, ActiveAccountID: "a", Accounts: []AccountEntry{a, {ID: "b"}}}
	if err != nil || !found || !reflect.DeepEqual(got, want) {
		t.Fatalf("loaded %+v, %v, %v", got, found, err)
	}
	clone := got.Clone()
	clone.Accounts[0].DisplayName = "changed"
	if entry, ok := got.Find("a"); !ok || entry != a {
		t.Fatalf("Find: %+v", entry)
	}
	if entry, ok := got.FindByUserID(a.UserID); !ok || entry != a {
		t.Fatalf("FindByUserID: %+v", entry)
	}
	if _, ok := got.FindByUserID(""); ok {
		t.Fatal("matched empty user ID")
	}
	got.ActiveAccountID = "b"
	got.Normalize()
	if got.ActiveAccountID != "b" {
		t.Fatal("lost active account")
	}
	got.Accounts = nil
	got.Normalize()
	if got.ActiveAccountID != "" {
		t.Fatal("kept stale active ID")
	}
}

func TestLoadAccountRegistryImportsAndDeletesLegacyJSON(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	db := openTestDB(t, t.TempDir())
	writeTree(t, dir, map[string]string{"accounts.json": `{"version":1,"active_account_id":"b","accounts":[{"id":"a","user_id":"@a:test"},{"id":"b","user_id":"@b:test","is_guest":true}]}`})
	got, found, err := LoadAccountRegistry(ctx, db, dir, func(err error) { t.Error(err) })
	if err != nil || !found || got.ActiveAccountID != "b" || len(got.Accounts) != 2 || !got.Accounts[1].IsGuest {
		t.Fatalf("imported = %+v, found=%v, err=%v", got, found, err)
	}
	if exists(filepath.Join(dir, "accounts.json")) {
		t.Fatal("legacy accounts.json was not deleted after import")
	}
	// Subsequent reads come from settings.db even without accounts.json.
	again, found, err := LoadAccountRegistry(ctx, db, dir, nil)
	if err != nil || !found || !reflect.DeepEqual(again, got) {
		t.Fatalf("reload = %+v, found=%v, err=%v", again, found, err)
	}
}

func TestLoadAccountRegistryRejectsNewerLegacyVersion(t *testing.T) {
	dir := t.TempDir()
	db := openTestDB(t, t.TempDir())
	writeTree(t, dir, map[string]string{"accounts.json": `{"version":2,"accounts":[{"id":"a"}]}`})
	_, _, err := LoadAccountRegistry(t.Context(), db, dir, nil)
	if !errors.Is(err, dbguard.ErrDatabaseDowngrade) {
		t.Fatalf("err = %v, want ErrDatabaseDowngrade", err)
	}
	if !exists(filepath.Join(dir, "accounts.json")) {
		t.Fatal("rejected accounts.json must not be deleted")
	}
}

func TestMigrateSingleAccountEmpty(t *testing.T) {
	d := accountFixture(t)
	db := openTestDB(t, d.Data)
	writeTree(t, d.Cache, map[string]string{"cache.db": "cache"})
	r, moved, err := MigrateSingleAccount(t.Context(), db, d, nil)
	if err != nil || moved || r.Version != 1 || exists(filepath.Join(d.Config, "accounts.json")) {
		t.Fatalf("empty migration: %+v, %v, %v", r, moved, err)
	}
}

func TestMigrateSingleAccount(t *testing.T) {
	d := accountFixture(t)
	d.Config = d.Data
	data := []string{"matrix.db", "matrix.db-wal", "matrix.db-shm", "sliding_sync.json", "secrets.id", "pickle.key"}
	cache := []string{"cache.db", "cache.db-wal", "cache.db-shm", "media/image"}
	for _, name := range data {
		writeTree(t, d.Data, map[string]string{name: name})
	}
	for _, name := range cache {
		writeTree(t, d.Cache, map[string]string{name: name})
	}
	keep := map[string][]string{d.Data: {"preferences.json", "instance.lock", "matrix.db.bak"}, d.Cache: {"profiles/p", "ui-trace.jsonl"}}
	for root, names := range keep {
		for _, name := range names {
			writeTree(t, root, map[string]string{name: name})
		}
	}
	db := openTestDB(t, d.Data)
	r, moved, err := MigrateSingleAccount(t.Context(), db, d, func(err error) { t.Error(err) })
	if err != nil || !moved || len(r.Accounts) != 1 || r.ActiveAccountID != r.Accounts[0].ID || !r.Accounts[0].MigratePrefs {
		t.Fatalf("migration: %+v, %v, %v", r, moved, err)
	}
	for root, names := range map[string][]string{d.Data: data, d.Cache: cache} {
		for _, name := range names {
			if exists(filepath.Join(root, name)) || readFile(t, filepath.Join(root, "accounts", r.ActiveAccountID, name)) != name {
				t.Errorf("failed to move %s", name)
			}
		}
		for _, name := range keep[root] {
			if readFile(t, filepath.Join(root, name)) != name {
				t.Errorf("changed %s", name)
			}
		}
	}
	writeTree(t, d.Data, map[string]string{"matrix.db": "later"})
	again, moved, err := MigrateSingleAccount(t.Context(), db, d, nil)
	if err != nil || moved || !reflect.DeepEqual(again, r) || readFile(t, filepath.Join(d.Data, "matrix.db")) != "later" {
		t.Fatalf("second migration: %+v, %v, %v", again, moved, err)
	}
}

func TestMigrateSingleAccountResume(t *testing.T) {
	for _, partial := range []bool{true, false} {
		d := accountFixture(t)
		writeTree(t, d.Data, map[string]string{"accounts/abc/matrix.db": "db"})
		if partial {
			writeTree(t, d.Data, map[string]string{"pickle.key": "key"})
		}
		db := openTestDB(t, d.Data)
		r, moved, err := MigrateSingleAccount(t.Context(), db, d, nil)
		if err != nil || !moved || r.ActiveAccountID != "abc" {
			t.Fatalf("resume: %+v, %v, %v", r, moved, err)
		}
		if partial && readFile(t, filepath.Join(d.Data, "accounts/abc/pickle.key")) != "key" {
			t.Fatal("lost key")
		}
	}
}

func TestMigrateSingleAccountConflict(t *testing.T) {
	for _, conflict := range []string{"matrix.db", "accounts/other/matrix.db", "accounts.json"} {
		d := accountFixture(t)
		writeTree(t, d.Data, map[string]string{"accounts/abc/matrix.db": "existing", "pickle.key": "key"})
		root := d.Data
		if conflict == "accounts.json" {
			root = d.Config
		}
		writeTree(t, root, map[string]string{conflict: "conflict"})
		db := openTestDB(t, d.Data)
		_, moved, err := MigrateSingleAccount(t.Context(), db, d, nil)
		if err == nil || moved || readFile(t, filepath.Join(root, conflict)) != "conflict" || readFile(t, filepath.Join(d.Data, "accounts/abc/matrix.db")) != "existing" || !exists(filepath.Join(d.Data, "pickle.key")) {
			t.Errorf("did not protect %s: %v", conflict, err)
		}
	}
}

func TestMigrateSingleAccountCacheConflict(t *testing.T) {
	d := accountFixture(t)
	writeTree(t, d.Data, map[string]string{"matrix.db": "db", "accounts/abc/pickle.key": "key"})
	writeTree(t, d.Cache, map[string]string{"cache.db": "old", "accounts/abc/cache.db": "new", "media/file": "image"})
	db := openTestDB(t, d.Data)
	var warnings []error
	_, moved, err := MigrateSingleAccount(t.Context(), db, d, func(err error) { warnings = append(warnings, err) })
	if err != nil || !moved || len(warnings) != 1 || !errors.Is(warnings[0], errBothCopies) {
		t.Fatalf("cache conflict: %v, %v, %v", moved, err, warnings)
	}
	for name, want := range map[string]string{"cache.db": "old", "accounts/abc/cache.db": "new", "accounts/abc/media/file": "image"} {
		if readFile(t, filepath.Join(d.Cache, name)) != want {
			t.Errorf("unexpected %s", name)
		}
	}
}

func TestCleanupAccountDirs(t *testing.T) {
	d := accountFixture(t)
	roots := []string{d.Config, d.Data, d.Cache}
	for _, root := range roots {
		writeTree(t, root, map[string]string{"accounts/a/file": "a", "accounts/b/file": "b", "accounts/c/file": "c", "outside": "keep"})
	}
	if err := CleanupAccountDirs(d, ".."); err == nil {
		t.Fatal("accepted traversal")
	}
	if err := CleanupAccountDirs(d, "a"); err != nil {
		t.Fatal(err)
	}
	for _, root := range roots {
		if exists(filepath.Join(root, "accounts/a")) || !exists(filepath.Join(root, "accounts/b/file")) || !exists(filepath.Join(root, "accounts/c/file")) {
			t.Fatalf("wrong account removed under %s", root)
		}
	}
	CleanupOrphanAccountDirs(d, AccountRegistry{Accounts: []AccountEntry{{ID: "b"}}}, func(err error) { t.Error(err) })
	for _, root := range roots {
		if exists(filepath.Join(root, "accounts/c")) || !exists(filepath.Join(root, "accounts/b/file")) || !exists(filepath.Join(root, "outside")) {
			t.Errorf("wrong orphan cleanup under %s", root)
		}
	}
}
