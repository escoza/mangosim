package p

type T struct {
	F int
	Emb
}

type Emb struct{}

func (T) M() {}

func (t *T) hidden() {}

const C = 1

var V = "a-name"

var kindRules = []string{"fencing"}

var untestedKinds = []string{}

func Exported() {}
