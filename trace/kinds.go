package trace

// The host's tracef formats, one Fmt constant per row of Kinds: a host
// call site names its row's constant, so a changed format is a change of
// the constant and every reader of the table sees it with the site
// (the plan document PR-1). FmtGuestOut is the guest
// writer's, the only row whose text a host line does not begin with.
const (
	FmtAcceptConn               = "accept conn=%d fd=%d"
	FmtBADRangeCleared          = "BAD RANGE %s cleared"
	FmtBADRangeNoFile           = "BAD RANGE path=%s: no such regular file, ignored"
	FmtBADRangeUntil            = "BAD RANGE %s until %s"
	FmtBranchSeed               = "branch seed=%d"
	FmtClockStep                = "CLOCK STEP mono+%v real%+v"
	FmtCloseListener            = "close listener %s"
	FmtCloseUDP                 = "close udp %s"
	FmtConnAbortedPowerOff      = "conn=%d %s to aborted socket: %s powered off, no RST"
	FmtConnAbortedRSTAt         = "conn=%d %s to aborted socket: RST to %s at %v"
	FmtConnAbortedRSTLost       = "conn=%d %s to aborted socket: RST to %s lost to partition"
	FmtConnAnsweredByRST        = "conn=%d %s answered by RST from %s%s"
	FmtConnCloseFIN             = "conn=%d close by %s: FIN"
	FmtConnCloseRST             = "conn=%d close by %s: RST (unread %dB)"
	FmtConnDROP                 = "conn=%d DROP %dB n%d->n%d (%s)"
	FmtConnDROPHeldByPartitions = "conn=%d DROP %s n%d->n%d (held %d times by partitions)"
	FmtConnDROPRetxGivenUp      = "conn=%d DROP %s n%d->n%d (behind a retransmit given up)"
	FmtConnDROPRetxGone         = "conn=%d DROP %dB n%d->n%d (RTO resend of a gone socket: %s)"
	FmtConnDROPRetxPartition    = "conn=%d DROP %dB n%d->n%d (RTO resend across partition: %s gives up)"
	FmtConnDataAfterClose       = "conn=%d data after close: RST to %s"
	FmtConnDeliver              = "conn=%d deliver %dB %08x to %s"
	FmtConnFIN                  = "conn=%d FIN to %s"
	FmtConnHalfOpen             = "conn=%d HALF-OPEN %dB n%d->n%d (op %d)"
	FmtConnHalfOpenDiscard      = "conn=%d half-open discard (%dB from %s)"
	FmtConnLOSTReset            = "conn=%d LOST %dB n%d->n%d (reset after %v)"
	FmtConnLostToPartition      = "conn=%d %s lost to partition (tick %d)"
	FmtConnProbeClose           = "conn=%d probe close (%s)"
	FmtConnProbeDiscard         = "conn=%d probe discard %dB (further data discarded silently)"
	FmtConnProbeOpen            = "conn=%d probe open to %s syn@%v"
	FmtConnRESETFault           = "conn=%d RESET fault"
	FmtConnRSTTo                = "conn=%d RST to %s"
	FmtConnRefusedAtArrival     = "conn=%d refused at arrival"
	FmtConnResendBackoff        = "conn=%d resend %dB n%d->n%d still cut, next due %v (RTO backoff %d)"
	FmtConnResendBehindChain    = "conn=%d resend %dB n%d->n%d due %v (behind the resend chain)"
	FmtConnResendRTO            = "conn=%d resend %dB n%d->n%d due %v (RTO)"
	FmtConnSYNACKLostPartition  = "conn=%d SYN-ACK lost to partition (send %d)"
	FmtConnSYNArrived           = "conn=%d SYN arrived at %s"
	FmtConnSYNLostPartition     = "conn=%d SYN lost to partition (send %d)"
	FmtConnSYNPoweredOffLost    = "conn=%d SYN to powered-off %s lost (send %d)"
	FmtConnSYNRetxStopped       = "conn=%d SYN retransmit stopped: %s %s"
	FmtConnTimeout              = "conn=%d %s timeout at %s"
	FmtCrashScopeArmed          = "crash scope: armed dir=%s mode=%v"
	FmtCrashScopeClosed         = "crash scope: closed dir=%s with no crash: %s"
	FmtCrashScopeEndRefused     = "crash scope: end refused: the open scope is on %s's disk"
	FmtCrashScopeGraftFailed    = "crash scope: graft of %s failed: %s"
	FmtCrashScopeNoCrash        = "crash scope: no crash (%d disk ops in scope)"
	FmtCrashScopePowerLoss      = "crash scope: power loss after disk op %d of %d"
	FmtCrashScopeRefused        = "crash scope: refused dir=%s: %s"
	FmtCrashScopeSurvive        = "crash scope: %d files, %d bytes survive in %s"
	FmtCrossFile                = "CROSS-FILE %s"
	FmtDialConn                 = "dial %s conn=%d fd=%d syn@%v"
	FmtDialRefused              = "dial %s refused"
	FmtDialUnreachable          = "dial %s unreachable"
	FmtDialUnreachableEndsGuest = "dial %s unreachable: outside the simulation, the host ends the guest"
	FmtDiskCrash                = "disk crash: %v"
	FmtDiskEIO                  = "disk: EIO %s"
	FmtDiskENOSPC               = "disk: ENOSPC %s"
	FmtDiskEROFS                = "disk: EROFS %s"
	FmtDiskFsyncLost            = "disk: fsync ino=%d LOST path=%s"
	FmtDiskFsyncPendingEIO      = "disk: fsync ino=%d EIO (pending errseq) path=%s"
	FmtDiskFullCleared          = "DISK FULL cleared"
	FmtDiskFullUntil            = "DISK FULL until %s"
	FmtDropRetransmit           = "drop %s n%d->n%d (retransmit after %v)"
	FmtExecEAGAIN               = "exec %s: EAGAIN (process limit)"
	FmtExecENOEXEC              = "exec %s: %s: ENOEXEC"
	FmtExecNotFound             = "exec %s: not found"
	FmtExit                     = "exit %d"
	FmtFSReadOnlyCleared        = "FS READ-ONLY cleared"
	FmtFSReadOnlyUntil          = "FS READ-ONLY until %s"
	FmtFSShutdownCleared        = "FS SHUTDOWN cleared"
	FmtFSShutdownUntil          = "FS SHUTDOWN until %s"
	FmtFaultsArmed              = "faults armed"
	FmtFaultsDisarmed           = "faults disarmed"
	FmtGuestError               = "error %s"
	FmtGuestOut                 = "| %s"
	FmtHeldBehindInFlight       = "held %s n%d->n%d behind an in-flight hold until %v"
	FmtHeldByPartition          = "held %s n%d->n%d by partition until %v"
	FmtHeldInFlight             = "held %s n%d->n%d by partition (in flight) until %v"
	FmtIsolateLeader            = "isolate-leader n%d oneway=%v until %v"
	FmtIsolateLeaderNone        = "isolate-leader: no leader known"
	FmtKill                     = "KILL"
	FmtKillAfterDiskOp          = "KILL (after disk op)"
	FmtKillAfterFsync           = "KILL (after fsync)"
	FmtKillDeferredDiskOp       = "KILL (deferred: disk op)"
	FmtKillDeferredFsync        = "KILL (deferred: fsync in progress)"
	FmtKillPowerLoss            = "KILL (power loss)"
	FmtKillPowerLossDown        = "KILL (power loss, process down)"
	FmtKillSignal               = "KILL signal %d"
	FmtLinkEXDEV                = "link %s %s: EXDEV (no hard links)"
	FmtListen                   = "listen %s fd=%d"
	FmtLivenessCancelRestart    = "LIVENESS cancel restart n%d at %v"
	FmtLivenessClear            = "LIVENESS clear at %v (core links clear)"
	FmtLivenessCore             = "LIVENESS core=%s%s at %v bound %v"
	FmtLivenessDropPartition    = "LIVENESS drop partition id=%d %v"
	FmtLivenessEnd              = "LIVENESS end %s %d n%d"
	FmtLivenessEndSlowDisk      = "LIVENESS end slow-disk %d n%d"
	FmtLivenessEndSlowIO        = "LIVENESS end slow-io %d n%d"
	FmtLivenessHealHold         = "LIVENESS heal partition id=%d %v, hold %v until %v"
	FmtLivenessHealPartition    = "LIVENESS heal partition id=%d %v"
	FmtLivenessHoldPartition    = "LIVENESS hold partition id=%d %v until %v"
	FmtLivenessHoldPause        = "LIVENESS hold pause n%d until %v"
	FmtLivenessHoldSlowDisk     = "LIVENESS hold slow-disk %d n%d until %v"
	FmtLivenessHoldSlowIO       = "LIVENESS hold slow-io %d n%d until %v"
	FmtLivenessPending          = "LIVENESS %s n%d at %v"
	FmtLivenessRestart          = "LIVENESS restart n%d"
	FmtLivenessUnpause          = "LIVENESS unpause n%d"
	FmtPause                    = "PAUSE until %v"
	FmtPctcpDemote              = "pctcp change j=%d seg=%d at=%v demote n%d->n%d"
	FmtPipe                     = "pipe fd=%d,%d"
	FmtPlanClockStep            = "plan clock-step n%d at %v mono+%v real%+v"
	FmtPlanCrossFile            = "plan cross-file n%d a=%s b=%s at %v"
	FmtPlanGeneric              = "plan %s %v%s at %v for %v"
	FmtPlanIsolateLeader        = "plan isolate-leader oneway=%v %v..%v"
	FmtPlanKill                 = "plan kill n%d at %v restart %v"
	FmtPlanOneWayPartition      = "plan one-way partition n%d->* %v..%v"
	FmtPlanPartition            = "plan partition %v %v..%v"
	FmtPlanPause                = "plan pause n%d at %v for %v"
	FmtPlanPowerLoss            = "plan power-loss n%d at %v restart %v"
	FmtPlanPowerLossAll         = "plan power-loss ALL at %v"
	FmtPlanSlowDisk             = "plan slow-disk n%d x%d at %v for %v"
	FmtPlanSlowIO               = "plan slow-io n%d x%d at %v for %v"
	FmtQuiescent                = "quiescent: nothing left to do"
	FmtRun                      = "run"
	FmtSlowDisk                 = "SLOW DISK x%d until %v"
	FmtSlowIO                   = "SLOW IO x%d until %v"
	FmtSpawn                    = "spawn"
	FmtSpawnBy                  = "spawn by %s: %s"
	FmtSpinyield                = "spinyield %v"
	FmtStop                     = "stop"
	FmtSupervisorRestart        = "SUPERVISOR restart n%d inc=%d after %v exit=%d"
	FmtUDPBind                  = "udp bind %s fd=%d"
	FmtUDPDROPNoSocket          = "udp DROP %dB to %s (no socket)"
	FmtUDPDROPPartition         = "udp DROP %dB to %s (partition)"
	FmtUDPDROPQueueFull         = "udp DROP %dB to %s (queue full)"
	FmtUDPDROPSend              = "udp DROP %dB n%d:%d->n%d:%d (partition)"
	FmtUDPDUP                   = "udp DUP %dB n%d:%d->n%d:%d"
	FmtUDPDeliver               = "udp deliver %dB %08x to %s"
	FmtUDPLost                  = "udp LOST %dB n%d:%d->n%d:%d"
	FmtUDPReorder               = "udp REORDER %dB n%d:%d->n%d:%d (skips the FIFO)"
	FmtUDPSend                  = "udp %s -> n%d:%d %dB %08x"
	FmtUDPUnreachable           = "udp %s -> %d.%d.%d.%d:%d unreachable"
	FmtUdpNomatch               = "udp to %s: no socket"
	FmtUnsupportedENOSYS        = "unsupported %s%s returns ENOSYS"
	FmtUnsupportedEndsGuest     = "unsupported %s%s is not implemented: the host ends the guest"
	FmtUnsupportedExecEnds      = "unsupported exec: %s: %s: the host ends the guest"
	FmtXsysGetrlimit            = "xsys: getrlimit %d = %s %s"
	FmtXsysGetrlimitEINVAL      = "xsys: getrlimit %d = EINVAL"
	FmtXsysIoctl                = "xsys: ioctl %d %s = %s"
	FmtXsysSetrlimit            = "xsys: setrlimit %d %s %s = %s"
	FmtXsysSetrlimitEINVAL      = "xsys: setrlimit %d = EINVAL"
	FmtXsysUname                = "xsys: uname"
)

// HostKind is one row of Kinds: one tracef format the host writes, what
// it is for, and whether the guest writer prints it.
type HostKind struct {
	Name   string // the row's name: the Fmt constant's identifier without "Fmt"; unique, appears in no trace byte
	Format string // the tracef format, exactly as the host prints it
	Doc    string // when the host writes it, one plain sentence
	Guest  bool   // true only for the guest writer's row ("| %s"), whose lines are no host first word
}

// Kinds is the closed table of the host's tracef formats: one row per
// format, one Fmt constant per row. TestKindsMatchSource pins it to the
// host source both ways (every site's resolved format is exactly one
// row's Format, every row's Format is written by at least one site), and
// hostWords (trace.go) derives HostWords and HostPrefixes from it. A new
// host format is a new constant and row; a draw indexes nothing here, so
// the row order is no trace contract.
var Kinds = []HostKind{
	{Name: "AcceptConn", Format: FmtAcceptConn, Doc: "The host accepts a guest's connection on a listening socket and hands it a file descriptor."},
	{Name: "BADRangeCleared", Format: FmtBADRangeCleared, Doc: "A bad-range disk fault's window ends and the host removes the range it added."},
	{Name: "BADRangeNoFile", Format: FmtBADRangeNoFile, Doc: "A disk fault's bad range names a path that is no regular file, so the host ignores it."},
	{Name: "BADRangeUntil", Format: FmtBADRangeUntil, Doc: "The host arms a bad-range disk fault on an inode range or path until a time."},
	{Name: "BranchSeed", Format: FmtBranchSeed, Doc: "The host applies the scenario's branch seed at the branch point."},
	{Name: "ClockStep", Format: FmtClockStep, Doc: "The host applies a clock-step fault to a node's monotonic and real clocks."},
	{Name: "CloseListener", Format: FmtCloseListener, Doc: "The host closes a guest's listening socket."},
	{Name: "CloseUDP", Format: FmtCloseUDP, Doc: "The host closes a guest's UDP socket."},
	{Name: "ConnAbortedPowerOff", Format: FmtConnAbortedPowerOff, Doc: "A segment reaches an aborted socket whose host is powered off, so no RST is sent."},
	{Name: "ConnAbortedRSTAt", Format: FmtConnAbortedRSTAt, Doc: "The host answers a segment to an aborted socket with a RST it delays to a time."},
	{Name: "ConnAbortedRSTLost", Format: FmtConnAbortedRSTLost, Doc: "The RST the host answers an aborted socket with is lost to a partition."},
	{Name: "ConnAnsweredByRST", Format: FmtConnAnsweredByRST, Doc: "A connection's probe or retransmit reaches a kernel with no such socket, which answers RST."},
	{Name: "ConnCloseFIN", Format: FmtConnCloseFIN, Doc: "A guest closes a connection and the host sends its FIN."},
	{Name: "ConnCloseRST", Format: FmtConnCloseRST, Doc: "A guest closes a connection that still holds unread data and the host answers RST."},
	{Name: "ConnDROP", Format: FmtConnDROP, Doc: "The host drops a segment a partition cuts and keeps its pre-resend text for the readers."},
	{Name: "ConnDROPHeldByPartitions", Format: FmtConnDROPHeldByPartitions, Doc: "A segment the partitions held too many times arrives and is dropped."},
	{Name: "ConnDROPRetxGivenUp", Format: FmtConnDROPRetxGivenUp, Doc: "A segment arrives behind a retransmit the host has given up on and is dropped."},
	{Name: "ConnDROPRetxGone", Format: FmtConnDROPRetxGone, Doc: "A retransmit reaches a socket that is gone and the host drops it."},
	{Name: "ConnDROPRetxPartition", Format: FmtConnDROPRetxPartition, Doc: "A retransmit crosses a partition again after the RTO and the host gives the socket up."},
	{Name: "ConnDataAfterClose", Format: FmtConnDataAfterClose, Doc: "Data arrives on a socket the guest has closed and the host answers RST."},
	{Name: "ConnDeliver", Format: FmtConnDeliver, Doc: "The host delivers a connection's segment to the peer socket."},
	{Name: "ConnFIN", Format: FmtConnFIN, Doc: "The host delivers a connection's FIN to the peer socket."},
	{Name: "ConnHalfOpen", Format: FmtConnHalfOpen, Doc: "The host injects a half-open connection fault: the segment is dropped and the peer of the sending node vanishes."},
	{Name: "ConnHalfOpenDiscard", Format: FmtConnHalfOpenDiscard, Doc: "The host discards the first data a guest writes to a half-open connection and drops later writes silently."},
	{Name: "ConnLOSTReset", Format: FmtConnLOSTReset, Doc: "A segment is lost for good and the host resets the connection after the RTO."},
	{Name: "ConnLostToPartition", Format: FmtConnLostToPartition, Doc: "A connection's probe or retransmit is lost to a partition at its tick."},
	{Name: "ConnProbeClose", Format: FmtConnProbeClose, Doc: "A silent-prober connection closes or ends for the reason it names."},
	{Name: "ConnProbeDiscard", Format: FmtConnProbeDiscard, Doc: "The host discards the first data written to a silent-prober connection and drops later writes silently."},
	{Name: "ConnProbeOpen", Format: FmtConnProbeOpen, Doc: "The host opens a silent-prober TCP connection to a listening socket."},
	{Name: "ConnRESETFault", Format: FmtConnRESETFault, Doc: "The host injects a reset fault on a connection."},
	{Name: "ConnRSTTo", Format: FmtConnRSTTo, Doc: "The host delivers a RST to a socket."},
	{Name: "ConnRefusedAtArrival", Format: FmtConnRefusedAtArrival, Doc: "A SYN arrives where no connection can be accepted and the host refuses it."},
	{Name: "ConnResendBackoff", Format: FmtConnResendBackoff, Doc: "A resend finds the partition still cut and the host backs its next one off."},
	{Name: "ConnResendBehindChain", Format: FmtConnResendBehindChain, Doc: "A dropped segment's resend waits behind the socket's earlier resend chain."},
	{Name: "ConnResendRTO", Format: FmtConnResendRTO, Doc: "A dropped segment's resend starts the socket's resend chain one RTO out."},
	{Name: "ConnSYNACKLostPartition", Format: FmtConnSYNACKLostPartition, Doc: "A partition of the return path loses the answer to one send of a SYN."},
	{Name: "ConnSYNArrived", Format: FmtConnSYNArrived, Doc: "A SYN arrives at a listening socket and the host records it."},
	{Name: "ConnSYNLostPartition", Format: FmtConnSYNLostPartition, Doc: "A partition loses one send of a SYN."},
	{Name: "ConnSYNPoweredOffLost", Format: FmtConnSYNPoweredOffLost, Doc: "A send of a SYN reaches a powered-off host and is lost."},
	{Name: "ConnSYNRetxStopped", Format: FmtConnSYNRetxStopped, Doc: "The host stops a SYN's retransmits for the reason it names."},
	{Name: "ConnTimeout", Format: FmtConnTimeout, Doc: "A connection's keepalive, retransmit or SYN timer gives up."},
	{Name: "CrashScopeArmed", Format: FmtCrashScopeArmed, Doc: "A guest's crash/recover helper opens a crash scope on a directory."},
	{Name: "CrashScopeClosed", Format: FmtCrashScopeClosed, Doc: "The end of the process that opened a crash scope (its exit, a kill, a signal, or a power loss) closes the scope with no crash."},
	{Name: "CrashScopeEndRefused", Format: FmtCrashScopeEndRefused, Doc: "A node ends a crash scope another disk's node opened, and the scope stays open."},
	{Name: "CrashScopeGraftFailed", Format: FmtCrashScopeGraftFailed, Doc: "The host could not replace a crash scope's directory with the crashed image's."},
	{Name: "CrashScopeNoCrash", Format: FmtCrashScopeNoCrash, Doc: "A crash scope ends with no crash point chosen and the directory stays as it is."},
	{Name: "CrashScopePowerLoss", Format: FmtCrashScopePowerLoss, Doc: "A crash scope ends and its image, taken after the chosen disk op, loses power."},
	{Name: "CrashScopeRefused", Format: FmtCrashScopeRefused, Doc: "The host refuses to open a crash scope and says why."},
	{Name: "CrashScopeSurvive", Format: FmtCrashScopeSurvive, Doc: "The host replaces a crash scope's directory with what survived the power loss."},
	{Name: "CrossFile", Format: FmtCrossFile, Doc: "The host reports a cross-file fault's armed pairing or refuses one."},
	{Name: "DialConn", Format: FmtDialConn, Doc: "The host connects a guest's dial and hands it the connection's file descriptor."},
	{Name: "DialRefused", Format: FmtDialRefused, Doc: "The host refuses a guest's dial to an address no node listens on."},
	{Name: "DialUnreachable", Format: FmtDialUnreachable, Doc: "A guest's dial reaches no node and the host reports it unreachable."},
	{Name: "DialUnreachableEndsGuest", Format: FmtDialUnreachableEndsGuest, Doc: "A guest dials an address outside the simulation and the host ends it."},
	{Name: "DiskCrash", Format: FmtDiskCrash, Doc: "A killed node's disk reports the crash state its guest died in."},
	{Name: "DiskEIO", Format: FmtDiskEIO, Doc: "The host injects an EIO error on a node's disk operation."},
	{Name: "DiskENOSPC", Format: FmtDiskENOSPC, Doc: "The host injects an out-of-space error on a node's disk operation."},
	{Name: "DiskEROFS", Format: FmtDiskEROFS, Doc: "The host injects a read-only-filesystem error on a node's disk operation."},
	{Name: "DiskFsyncLost", Format: FmtDiskFsyncLost, Doc: "A fsync that reported success loses its write in the host's disk fault."},
	{Name: "DiskFsyncPendingEIO", Format: FmtDiskFsyncPendingEIO, Doc: "A fsync reports an earlier writeback error the disk held for the inode."},
	{Name: "DiskFullCleared", Format: FmtDiskFullCleared, Doc: "A disk-full fault's window ends and the host clears the state."},
	{Name: "DiskFullUntil", Format: FmtDiskFullUntil, Doc: "The host sets a node's disk-full state until a time."},
	{Name: "DropRetransmit", Format: FmtDropRetransmit, Doc: "The host drops a segment a partition cuts and reschedules its retransmit."},
	{Name: "ExecEAGAIN", Format: FmtExecEAGAIN, Doc: "A guest's exec exceeds the process limit and the host refuses it."},
	{Name: "ExecENOEXEC", Format: FmtExecENOEXEC, Doc: "A guest's exec names a file that is no executable and the host refuses it."},
	{Name: "ExecNotFound", Format: FmtExecNotFound, Doc: "A guest's exec names a program the host cannot resolve."},
	{Name: "Exit", Format: FmtExit, Doc: "A guest process exits with its code."},
	{Name: "FSReadOnlyCleared", Format: FmtFSReadOnlyCleared, Doc: "A read-only-filesystem fault's window ends and the host clears the state."},
	{Name: "FSReadOnlyUntil", Format: FmtFSReadOnlyUntil, Doc: "The host sets a node's read-only-filesystem state until a time."},
	{Name: "FSShutdownCleared", Format: FmtFSShutdownCleared, Doc: "A filesystem-shutdown fault's window ends and the host clears the state."},
	{Name: "FSShutdownUntil", Format: FmtFSShutdownUntil, Doc: "The host sets a node's filesystem-shutdown state until a time."},
	{Name: "FaultsArmed", Format: FmtFaultsArmed, Doc: "The guest's stdout opens the arm window and the host arms its fault knobs."},
	{Name: "FaultsDisarmed", Format: FmtFaultsDisarmed, Doc: "The guest's stdout closes the arm window and the host restores the Config's knobs."},
	{Name: "GuestError", Format: FmtGuestError, Doc: "A guest's main returned an error and the host prints it."},
	{Name: "GuestOut", Format: FmtGuestOut, Doc: "The guest writes a line to its stdout.", Guest: true},
	{Name: "HeldBehindInFlight", Format: FmtHeldBehindInFlight, Doc: "A segment arrives behind one the partition already holds and waits with it."},
	{Name: "HeldByPartition", Format: FmtHeldByPartition, Doc: "A partition holds a segment a guest sends until it heals."},
	{Name: "HeldInFlight", Format: FmtHeldInFlight, Doc: "A segment is in flight when its partition cuts and the host holds it until the heal."},
	{Name: "IsolateLeader", Format: FmtIsolateLeader, Doc: "The host isolates the leader from every peer for the fault's span."},
	{Name: "IsolateLeaderNone", Format: FmtIsolateLeaderNone, Doc: "An isolate-leader fault fires while no leader is known and the host applies nothing."},
	{Name: "Kill", Format: FmtKill, Doc: "The host kills a node's process."},
	{Name: "KillAfterDiskOp", Format: FmtKillAfterDiskOp, Doc: "A killed node in a disk operation dies when the operation ends."},
	{Name: "KillAfterFsync", Format: FmtKillAfterFsync, Doc: "A killed node in an fsync dies when the fsync ends."},
	{Name: "KillDeferredDiskOp", Format: FmtKillDeferredDiskOp, Doc: "A kill arrives while a node is in a disk operation and is deferred to the operation's end."},
	{Name: "KillDeferredFsync", Format: FmtKillDeferredFsync, Doc: "A kill arrives while a node is in an fsync and is deferred to the fsync's end."},
	{Name: "KillPowerLoss", Format: FmtKillPowerLoss, Doc: "The host power-losses a node and stops its process with it."},
	{Name: "KillPowerLossDown", Format: FmtKillPowerLossDown, Doc: "The host power-losses a node whose process is already down."},
	{Name: "KillSignal", Format: FmtKillSignal, Doc: "The host kills a guest process with a signal."},
	{Name: "LinkEXDEV", Format: FmtLinkEXDEV, Doc: "A guest's link call would cross files and the host refuses it with EXDEV."},
	{Name: "Listen", Format: FmtListen, Doc: "The host opens a guest's listening socket and hands it a file descriptor."},
	{Name: "LivenessCancelRestart", Format: FmtLivenessCancelRestart, Doc: "A node's pending liveness restart is cancelled at a time."},
	{Name: "LivenessClear", Format: FmtLivenessClear, Doc: "The host clears the core links at a time and reports the liveness heal."},
	{Name: "LivenessCore", Format: FmtLivenessCore, Doc: "The host reports a node's core-link liveness state and the bound it is checked against."},
	{Name: "LivenessDropPartition", Format: FmtLivenessDropPartition, Doc: "The host drops a liveness partition's side."},
	{Name: "LivenessEnd", Format: FmtLivenessEnd, Doc: "The host ends a liveness fault of the named kind on a node."},
	{Name: "LivenessEndSlowDisk", Format: FmtLivenessEndSlowDisk, Doc: "The host ends a node's slow-disk liveness fault."},
	{Name: "LivenessEndSlowIO", Format: FmtLivenessEndSlowIO, Doc: "The host ends a node's slow-io liveness fault."},
	{Name: "LivenessHealHold", Format: FmtLivenessHealHold, Doc: "The host heals a liveness partition and holds one side's traffic until a time."},
	{Name: "LivenessHealPartition", Format: FmtLivenessHealPartition, Doc: "The host heals a liveness partition."},
	{Name: "LivenessHoldPartition", Format: FmtLivenessHoldPartition, Doc: "The host holds a liveness partition's side until a time."},
	{Name: "LivenessHoldPause", Format: FmtLivenessHoldPause, Doc: "The host holds a paused node's liveness restart until a time."},
	{Name: "LivenessHoldSlowDisk", Format: FmtLivenessHoldSlowDisk, Doc: "The host holds a node's slow-disk liveness fault until a time."},
	{Name: "LivenessHoldSlowIO", Format: FmtLivenessHoldSlowIO, Doc: "The host holds a node's slow-io liveness fault until a time."},
	{Name: "LivenessPending", Format: FmtLivenessPending, Doc: "A node's liveness restart or cancel becomes pending at a time."},
	{Name: "LivenessRestart", Format: FmtLivenessRestart, Doc: "The host restarts a node its liveness fault stopped."},
	{Name: "LivenessUnpause", Format: FmtLivenessUnpause, Doc: "The host unpauses a node its liveness fault paused."},
	{Name: "Pause", Format: FmtPause, Doc: "The host pauses a node until a time."},
	{Name: "PctcpDemote", Format: FmtPctcpDemote, Doc: "The net scheduler demotes a connection's path to a slower pacing class."},
	{Name: "Pipe", Format: FmtPipe, Doc: "The host opens a guest's pipe and hands it both file descriptors."},
	{Name: "PlanClockStep", Format: FmtPlanClockStep, Doc: "The plan schedules a clock-step fault on a node."},
	{Name: "PlanCrossFile", Format: FmtPlanCrossFile, Doc: "The plan schedules a cross-file fault between two paths on a node."},
	{Name: "PlanGeneric", Format: FmtPlanGeneric, Doc: "The host schedules the plan's disk state change on the nodes it names."},
	{Name: "PlanIsolateLeader", Format: FmtPlanIsolateLeader, Doc: "The plan schedules an isolate-leader fault for a span."},
	{Name: "PlanKill", Format: FmtPlanKill, Doc: "The plan schedules a kill fault on a node with its restart."},
	{Name: "PlanOneWayPartition", Format: FmtPlanOneWayPartition, Doc: "The plan schedules a one-way partition out of a node."},
	{Name: "PlanPartition", Format: FmtPlanPartition, Doc: "The plan schedules a partition between node sides for a span."},
	{Name: "PlanPause", Format: FmtPlanPause, Doc: "The plan schedules a pause fault on a node."},
	{Name: "PlanPowerLoss", Format: FmtPlanPowerLoss, Doc: "The plan schedules a power-loss fault on a node with its restart."},
	{Name: "PlanPowerLossAll", Format: FmtPlanPowerLossAll, Doc: "The plan schedules a power loss of every node at once."},
	{Name: "PlanSlowDisk", Format: FmtPlanSlowDisk, Doc: "The plan schedules a slow-disk fault on a node."},
	{Name: "PlanSlowIO", Format: FmtPlanSlowIO, Doc: "The plan schedules a slow-io fault on a node."},
	{Name: "Quiescent", Format: FmtQuiescent, Doc: "The sim loop finds no event left and stops the run."},
	{Name: "Run", Format: FmtRun, Doc: "The host runs a node's next scheduler step and traces it."},
	{Name: "SlowDisk", Format: FmtSlowDisk, Doc: "The host slows a node's disk by a factor until a time."},
	{Name: "SlowIO", Format: FmtSlowIO, Doc: "The host slows a node's io by a factor until a time."},
	{Name: "Spawn", Format: FmtSpawn, Doc: "The host spawns a guest process."},
	{Name: "SpawnBy", Format: FmtSpawnBy, Doc: "A guest process spawns a child and the host prints its command line."},
	{Name: "Spinyield", Format: FmtSpinyield, Doc: "A guest spins on host calls too long and the host blocks it for the spin-yield time."},
	{Name: "Stop", Format: FmtStop, Doc: "The sim loop reaches the run's stop time and stops it."},
	{Name: "SupervisorRestart", Format: FmtSupervisorRestart, Doc: "The supervisor restarts a node after its exit."},
	{Name: "UDPBind", Format: FmtUDPBind, Doc: "The host binds a guest's UDP socket and hands it a file descriptor."},
	{Name: "UDPDROPNoSocket", Format: FmtUDPDROPNoSocket, Doc: "A datagram arrives at an address with no socket and the host drops it."},
	{Name: "UDPDROPPartition", Format: FmtUDPDROPPartition, Doc: "A partition drops a datagram on its arrival."},
	{Name: "UDPDROPQueueFull", Format: FmtUDPDROPQueueFull, Doc: "A datagram arrives at a socket whose queue is full and the host drops it."},
	{Name: "UDPDROPSend", Format: FmtUDPDROPSend, Doc: "A partition drops a datagram a guest sends."},
	{Name: "UDPDUP", Format: FmtUDPDUP, Doc: "The host duplicates a datagram a guest sends."},
	{Name: "UDPDeliver", Format: FmtUDPDeliver, Doc: "The host delivers a datagram to a guest's UDP socket."},
	{Name: "UDPLost", Format: FmtUDPLost, Doc: "The host loses a datagram a guest sends."},
	{Name: "UDPReorder", Format: FmtUDPReorder, Doc: "The host reorders a datagram past its socket's FIFO."},
	{Name: "UDPSend", Format: FmtUDPSend, Doc: "The host sends a guest's datagram to its peer."},
	{Name: "UDPUnreachable", Format: FmtUDPUnreachable, Doc: "A guest's datagram reaches no node and the host reports it unreachable."},
	{Name: "UdpNomatch", Format: FmtUdpNomatch, Doc: "A guest's UDP send reached an address no socket held (mangosim.udp_nomatch); one line per distinct address of the node."},
	{Name: "UnsupportedENOSYS", Format: FmtUnsupportedENOSYS, Doc: "A guest calls a host function the simulation does not implement and it returns ENOSYS."},
	{Name: "UnsupportedEndsGuest", Format: FmtUnsupportedEndsGuest, Doc: "A guest calls a host function the simulation does not implement and the host ends it."},
	{Name: "UnsupportedExecEnds", Format: FmtUnsupportedExecEnds, Doc: "A guest execs a form the simulation does not support and the host ends it."},
	{Name: "XsysGetrlimit", Format: FmtXsysGetrlimit, Doc: "The host answers a guest's getrlimit with its two limits."},
	{Name: "XsysGetrlimitEINVAL", Format: FmtXsysGetrlimitEINVAL, Doc: "A guest's getrlimit resource is outside the simulation's set and returns EINVAL."},
	{Name: "XsysIoctl", Format: FmtXsysIoctl, Doc: "The host answers a guest's ioctl with its result."},
	{Name: "XsysSetrlimit", Format: FmtXsysSetrlimit, Doc: "The host applies a guest's setrlimit and answers with its result."},
	{Name: "XsysSetrlimitEINVAL", Format: FmtXsysSetrlimitEINVAL, Doc: "A guest's setrlimit resource is outside the simulation's set and returns EINVAL."},
	{Name: "XsysUname", Format: FmtXsysUname, Doc: "A guest calls uname and the host fills its fields."},
}
