package domain

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestProjectValidate(t *testing.T) {
	var nilProject *Project
	assert.Error(t, nilProject.Validate())
	assert.Error(t, (&Project{}).Validate())
	assert.Error(t, (&Project{Name: "X", RepositoryPath: "/tmp/x"}).Validate())
	assert.Error(t, (&Project{ID: "p1", RepositoryPath: "/tmp/x"}).Validate())
	assert.Error(t, (&Project{ID: "p1", Name: "X"}).Validate())
	assert.Error(t, (&Project{ID: "p1", Name: "  ", RepositoryPath: "/tmp/x"}).Validate())
	assert.NoError(t, (&Project{ID: "p1", Name: "X", RepositoryPath: "/tmp/x"}).Validate())
}

func TestProjectRequestValidate(t *testing.T) {
	var nilReq *ProjectRequest
	assert.Error(t, nilReq.Validate())
	assert.Error(t, (&ProjectRequest{RepositoryPath: "/tmp/x"}).Validate())
	assert.Error(t, (&ProjectRequest{Name: "X"}).Validate())
	assert.NoError(t, (&ProjectRequest{Name: "X", RepositoryPath: "/tmp/x"}).Validate())
}

func TestParseProjectMode(t *testing.T) {
	// Пустая строка — production (обратная совместимость).
	m, err := ParseProjectMode("")
	assert.NoError(t, err)
	assert.Equal(t, ModeProduction, m)

	m, err = ParseProjectMode("  Stalker ")
	assert.NoError(t, err)
	assert.Equal(t, ModeStalker, m)

	m, err = ParseProjectMode("PRODUCTION")
	assert.NoError(t, err)
	assert.Equal(t, ModeProduction, m)

	_, err = ParseProjectMode("turbo")
	assert.Error(t, err)
}

func TestProjectValidateMode(t *testing.T) {
	p := &Project{ID: "p1", Name: "X", RepositoryPath: "/tmp/x"}
	assert.NoError(t, p.Validate()) // пустой режим допустим (→ production)

	p.Mode = ModeStalker
	assert.NoError(t, p.Validate())

	p.Mode = ProjectMode("turbo")
	assert.Error(t, p.Validate())
}
