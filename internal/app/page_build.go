package app

// beginPageBuild counts a page that Ether is building as a waiting client: the
// upgrade's copy and the other work after a start give way to it.
func (a *App) beginPageBuild() func() {
	if a.sqliteReadGate == nil {
		return func() {}
	}
	return a.sqliteReadGate.ClientRequest()
}
