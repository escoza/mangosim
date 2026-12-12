//go:build !wasip1

package mangosim

// eventLead is empty in native builds so Event writes plain "EV <kind> ...\n"
// with no marker byte.
const eventLead = ""
