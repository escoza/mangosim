		// mangosim sched set: inserted before this line of runqget by stdoverlay/sched.go (fixSched); not a file.
		if mangosimSched && t-h > 1 { // run a seeded-random runnable G: swap it to the head, the CAS below consumes it
			j := mangosimSchedPick(pp, h, t)
			pp.runq[h%uint32(len(pp.runq))], pp.runq[j%uint32(len(pp.runq))] = pp.runq[j%uint32(len(pp.runq))], pp.runq[h%uint32(len(pp.runq))]
		}
