// Command cpbackup creates an online SQLite snapshot and verifies it.
//
// Usage:
//
//	go run ./cmd/cpbackup -db ../data/control_plane.db -out ../data/backups/control_plane-<stamp>.db
//
// The destination must not exist. Keep the snapshot outside the live DB volume
// (and encrypt it with the machine's secret-protection mechanism) according to
// the deployment runbook.
package main

import (
	"flag"
	"fmt"
	"os"
	"strings"

	"botcontrolplane/internal/secrets"
	"botcontrolplane/internal/store"
)

func main() {
	dbPath := flag.String("db", "", "source SQLite database path")
	outPath := flag.String("out", "", "destination snapshot path (must not exist)")
	encrypt := flag.Bool("encrypt", false, "encrypt the snapshot with the current user's DPAPI key")
	decrypt := flag.Bool("decrypt", false, "decrypt a DPAPI snapshot instead of creating one")
	inPath := flag.String("in", "", "encrypted snapshot path for -decrypt")
	flag.Parse()
	if *decrypt {
		if *inPath == "" || *outPath == "" {
			fmt.Fprintln(os.Stderr, "cpbackup: -in and -out are required with -decrypt")
			os.Exit(2)
		}
		if err := decryptSnapshot(*inPath, *outPath); err != nil {
			fmt.Fprintf(os.Stderr, "cpbackup: decrypt: %v\n", err)
			os.Exit(1)
		}
		result, err := store.IntegrityCheck(*outPath)
		if err != nil || result != "ok" {
			fmt.Fprintf(os.Stderr, "cpbackup: integrity_check=%s err=%v\n", result, err)
			os.Exit(1)
		}
		fmt.Printf("restore ok: %s integrity=ok\n", *outPath)
		return
	}
	if *dbPath == "" || *outPath == "" {
		fmt.Fprintln(os.Stderr, "cpbackup: -db and -out are required")
		os.Exit(2)
	}
	db, err := store.Open(*dbPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cpbackup: open: %v\n", err)
		os.Exit(1)
	}
	defer db.Close()
	if err := db.BackupTo(*outPath); err != nil {
		fmt.Fprintf(os.Stderr, "cpbackup: backup: %v\n", err)
		os.Exit(1)
	}
	result, err := store.IntegrityCheck(*outPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cpbackup: verify: %v\n", err)
		os.Exit(1)
	}
	if result != "ok" {
		fmt.Fprintf(os.Stderr, "cpbackup: integrity_check=%s\n", result)
		os.Exit(1)
	}
	if *encrypt {
		if err := encryptSnapshot(*outPath); err != nil {
			fmt.Fprintf(os.Stderr, "cpbackup: encrypt: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("backup ok: %s.dpapi (encrypted) integrity=ok\n", *outPath)
		return
	}
	info, _ := os.Stat(*outPath)
	fmt.Printf("backup ok: %s (%d bytes) integrity=ok\n", *outPath, info.Size())
}

func encryptSnapshot(path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	protected, err := secrets.Protect(string(raw))
	if err != nil {
		return err
	}
	if err := os.WriteFile(path+".dpapi", []byte(protected+"\n"), 0o600); err != nil {
		return err
	}
	return os.Remove(path)
}

func decryptSnapshot(path, out string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	plain, err := secrets.Unprotect(strings.TrimSpace(string(raw)))
	if err != nil {
		return err
	}
	if _, err := os.Stat(out); err == nil {
		return fmt.Errorf("destination exists: %s", out)
	}
	return os.WriteFile(out, []byte(plain), 0o600)
}
