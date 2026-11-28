package main

import "go.escoza.com/mangosim/raftguest/workload"

// runClient runs the shared client workload (see package workload).
func runClient(o opts, nw Net) error {
	return workload.Run(workload.Options{
		N: o.n, Clients: o.clients, Keys: o.keys, ReadMode: o.readMode,
		ClientStart: o.clientStart, ClientStop: o.clientStop, DumpAt: o.dumpAt, OpTimeout: opTimeout, Out: o.out, GetPut: o.getPut,
	}, nw)
}
