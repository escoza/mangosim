package b

type Svc struct{}

func (s *Svc) Do() {}

type Data struct{ X int }

type Iface interface{ Do() }

type Other struct{}

func (Other) M() {}
