package spacefp

import "testing"

func Test_Pass(t *testing.T) {
	if Test_Helper(1) != 2 {
		t.Fatal("unexpected")
	}
}

func Test_Two(t *testing.T) {}
