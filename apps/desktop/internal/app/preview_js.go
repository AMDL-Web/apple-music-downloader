//go:build js

package app

import "errors"

type previewQueue struct {
	done chan struct{}
}

func (q *previewQueue) tryPost(func()) bool             { return false }
func (q *previewQueue) tryPostNoSync(func()) bool       { return false }
func (q *previewQueue) tryPostWith(func(), func()) bool { return false }
func (q *previewQueue) do(func()) bool                  { return false }

func (a *App) runPreview() error {
	return errors.New("-preview is not supported in the browser build")
}
