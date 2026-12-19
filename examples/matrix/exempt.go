package matrix

// exempt are the feature keys that are not detection features, each with the
// one-line reason. A key here is
// accounted for without a row; a key no row and no entry names fails
// TestMatrixComplete.
var exempt = map[string]string{
	"cfg.Branch":          "S-fork: a replay and search aid; it changes where a run branches, not what it finds",
	"cfg.RandKills":       "exempt until a row isolates the random kill draw (plan kind crash covers kill and restart)",
	"cfg.Arm":             "exempt until a row plants a bug only an armed fault window finds",
	"cfg.ClockCharge":     "T-clockcharge: a realism knob, not a fault; no planted bug class",
	"cfg.ClockPhase":      "T-clockphase: a realism knob, not a fault; no planted bug class",
	"cfg.ClockStep":       "a realism knob (fixed compute skew), not a fault; the fault is plan.clock-step (row T-clockstep)",
	"cfg.Epoch":           "T-clockepoch: a realism knob, not a fault; no planted bug class",
	"cfg.SpinYield":       "T-spinyield: a realism knob, not a fault",
	"disk.AtomicTruncate": "parameter of a torn crash (D-torn), not a feature",
	"disk.FsyncLat":       "parameter of D-slowdisk, not a feature",
	"disk.PageSize":       "parameter of D-fsyncerr, not a feature",
	"disk.ReadLat":        "L1: a realism knob (per-call latency), not a fault; no planted bug class",
	"disk.WriteLat":       "L1: a realism knob (per-call latency), not a fault; no planted bug class",
	"disk.OpLat":          "L1: a realism knob (per-call latency), not a fault; no planted bug class",
	"disk.SectorSize":     "parameter of D-torn, not a feature",
	"net.MinLat":          "latency range: the baseline every row runs under",
	"net.MaxLat":          "latency range: the baseline every row runs under",
	"net.RTO":             "parameter of N-drop and N-partdrop, not a feature",
	"net.SlowProb":        "latency tail: a parameter, not a fault",
	"net.SlowLat":         "latency tail: a parameter, not a fault",
	"net.ResetProb":       "exempt until an example plants a bug a connection reset finds",
	"net.LossProb":        "exempt until an example plants a bug a final loss finds (N-drop covers the retransmit)",
	"net.RandWindow":      "parameter of N-partition, not a feature",
	"net.UDPReorderProb":  "exempt until a UDP example exists",
	"net.UDPDupProb":      "exempt until a UDP example exists",
	"exec.none":           "arms no faults",
	"exec.default":        "an alias of exec.all",
	"search.random":       "S-random: the seeded sweep every row's on arm already is",
}
