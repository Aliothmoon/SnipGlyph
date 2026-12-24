//go:build windows

package export

import (
	"testing"
	"testing/synctest"
)

func TestMemGateHoldsImagesBackUntilMemoryIsFree(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newMemGate(100)
		leave := g.enter(60)
		entered := false
		go func() {
			g.enter(500)()
			entered = true
		}()
		synctest.Wait()
		if entered {
			t.Error("an image over the budget ran beside another one")
		}
		g.enter(40)()
		leave()
		synctest.Wait()
		if !entered || g.free != 100 {
			t.Errorf("entered=%v, %d bytes free after everything left", entered, g.free)
		}
	})
}

func TestRecodeBudgetReadsFreeMemory(t *testing.T) {
	if n := recodeBudget(); n <= minRecodeBudget || n > 1<<40 {
		t.Errorf("budget is %d bytes", n)
	}
}
