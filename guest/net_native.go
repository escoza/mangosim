//go:build !wasip1

package main

import (
	"go.escoza.com/mangosim/kv"
	"go.escoza.com/mangosim/simnet"
)

func mkNet(id int) kv.Net { return simnet.Net{ID: id} }
