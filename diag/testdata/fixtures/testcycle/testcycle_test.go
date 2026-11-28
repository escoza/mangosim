package testcycle

import (
	"testing"

	"go.escoza.com/mangosim/diag/testdata/fixtures/testcycle/helper"
)

func TestOne(t *testing.T) { _ = helper.Two() }
