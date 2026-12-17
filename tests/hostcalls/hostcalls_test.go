package hostcalls

import (
	"testing"

	"github.com/cleat-team/cleat/tests/hostcalls/guard"
)

func TestEveryHostCallIsCoveredOrListed(t *testing.T) {
	tree, err := guard.LoadTree("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, violation := range guard.CheckTree(tree) {
		t.Error(violation)
	}
}
