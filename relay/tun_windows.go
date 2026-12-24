// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package relay

func (t *tunApp) RingFullDrops() uint64    { return t.dev.RingFullDrops() }
func (a *routedApp) RingFullDrops() uint64 { return a.inner.RingFullDrops() }
