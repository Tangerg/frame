// Package retirement explains why an installation cannot retire yet. Observe
// joins the Host's live instances and retained dependencies with the durable
// execution and Use protection in a SQLite store, so an operator sees which
// instance, execution or Use still holds the installation and which proof
// would release it. The view is diagnostic: it never changes a retirement
// decision, and partial observation failures are reported in View.Errors.
package retirement
