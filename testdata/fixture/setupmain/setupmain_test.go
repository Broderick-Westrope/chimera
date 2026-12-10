package setupmain

import (
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	_ = Prepare(3)
	os.Exit(m.Run())
}

func TestNothing(t *testing.T) {}
