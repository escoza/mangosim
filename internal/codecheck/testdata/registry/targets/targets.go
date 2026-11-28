package targets

// All's declaration is the one allowed assignment of the plain name.
var All = []int{1}

func Swap() { All = nil }

// Define's := range defines a new All: a clean read, not a registry write.
func Define(x []int) {
	for All := range x {
		_ = All
	}
}
