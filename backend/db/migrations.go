// Package db supplies the ordered, read-only migrations embedded in lpmm.
package db

import (
	"crypto/sha256"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"strings"
)

//go:embed migrations/*.sql
var source embed.FS

type Migration struct {
	Name   string
	Digest string
	Up     string
}

var migrationName = regexp.MustCompile("^[0-9]{5}_[a-z0-9_]+[.]sql$")

func Migrations() ([]Migration, error) { return read(source) }

func read(files fs.FS) ([]Migration, error) {
	entries, err := fs.ReadDir(files, "migrations")
	if err != nil {
		return nil, err
	}
	var out []Migration
	for i, f := range entries {
		name := f.Name()
		if !migrationName.MatchString(name) || !strings.HasPrefix(name, fmt.Sprintf("%05d_", i+1)) {
			return nil, errors.New("迁移版本必须从 00001 连续编号")
		}
		raw, err := fs.ReadFile(files, "migrations/"+name)
		if err != nil {
			return nil, err
		}
		sql := string(raw)
		up, _, _ := strings.Cut(sql, "-- +goose Down")
		_, body, _ := strings.Cut(up, "-- +goose Up")
		if strings.Count(sql, "-- +goose Down") != 1 || strings.Count(sql, "-- +goose Up") != 1 || strings.TrimSpace(body) == "" {
			return nil, errors.New("迁移文件必须有唯一且有序的 Up 与 Down 分段")
		}
		out = append(out, Migration{Name: name, Digest: fmt.Sprintf("%x", sha256.Sum256(raw)), Up: body})
	}
	return out, nil
}
