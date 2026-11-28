//go:build !wasip1

package main

import "go.escoza.com/mangosim/simnet"

func mkNet(id int) Net { return simnet.Net{ID: id} }
