package document

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/Tangerg/frame"
	"github.com/Tangerg/frame/internal/localfile"
	"github.com/Tangerg/frame/sqlite"
	"github.com/Tangerg/frame/value"
)

type PublicationIntent struct {
	Publisher value.Digest `json:"publisher"`
	CommandID value.Digest `json:"commandId"`
}

type PublicationReceipt struct {
	Digest value.Digest `json:"digest"`
	Bytes  int64        `json:"bytes"`
}

var ErrPublicationRefused = errors.New("document: validation refused publication")

// Publisher owns the external effect and its receipt. A task whose reply was
// lost may read the original receipt without making the write again.
type Publisher interface {
	Identity() value.Digest
	Publish(context.Context, value.Digest, io.Reader) (PublicationReceipt, error)
	Receipt(context.Context, value.Digest) (PublicationReceipt, error)
	Open(context.Context, value.Digest) (io.ReadCloser, error)
}

type PublicationStore struct {
	root     *os.Root
	identity value.Digest
}

func OpenPublicationStore(directory string) (*PublicationStore, error) {
	if directory == "" {
		return nil, frame.ErrInvalid
	}
	path, err := filepath.Abs(directory)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(path, localfile.PrivateDirectoryMode); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	return &PublicationStore{root: root, identity: value.Hash([]byte(path))}, nil
}

func (s *PublicationStore) Identity() value.Digest { return s.identity }

func (s *PublicationStore) Close() error { return s.root.Close() }

func (s *PublicationStore) Publish(ctx context.Context, id value.Digest, content io.Reader) (_ PublicationReceipt, err error) {
	if id.Validate() != nil || value.IsNil(content) {
		return PublicationReceipt{}, frame.ErrInvalid
	}
	staged := ".publishing-" + rand.Text()
	file, err := s.root.OpenFile(staged, os.O_WRONLY|os.O_CREATE|os.O_EXCL, localfile.PrivateFileMode)
	if err != nil {
		return PublicationReceipt{}, err
	}
	defer func() { err = errors.Join(err, s.root.Remove(staged)) }()
	receipt, err := measurePublication(ctx, file, content)
	if err == nil {
		err = file.Sync()
	}
	if err := errors.Join(err, file.Close(), frame.ContextError(ctx)); err != nil {
		return PublicationReceipt{}, err
	}
	if err := s.root.Link(staged, publicationFile(id)); err != nil {
		return PublicationReceipt{}, err
	}
	return receipt, s.sync()
}

func (s *PublicationStore) Open(ctx context.Context, id value.Digest) (io.ReadCloser, error) {
	if err := id.Validate(); err != nil {
		return nil, err
	}
	if err := frame.ContextError(ctx); err != nil {
		return nil, err
	}
	return localfile.OpenRegularIn(s.root, publicationFile(id))
}

func (s *PublicationStore) Receipt(ctx context.Context, id value.Digest) (_ PublicationReceipt, err error) {
	file, err := s.Open(ctx, id)
	if err != nil {
		return PublicationReceipt{}, err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	receipt, err := measurePublication(ctx, io.Discard, file)
	if err != nil {
		return PublicationReceipt{}, err
	}
	return receipt, s.sync()
}

func (s *PublicationStore) sync() error {
	directory, err := s.root.Open(".")
	if err != nil {
		return err
	}
	return errors.Join(directory.Sync(), directory.Close())
}

func publicationFile(id value.Digest) string { return id.String() + ".html" }

type publicationReader struct {
	io.Reader
	ctx context.Context
}

func (r publicationReader) Read(chunk []byte) (int, error) {
	if err := frame.ContextError(r.ctx); err != nil {
		return 0, err
	}
	return r.Reader.Read(chunk)
}

func measurePublication(ctx context.Context, output io.Writer, input io.Reader) (PublicationReceipt, error) {
	digest := sha256.New()
	bounded := io.LimitReader(publicationReader{input, ctx}, maximumConvertedHTMLBytes+1)
	size, err := io.Copy(io.MultiWriter(output, digest), bounded)
	if err != nil {
		return PublicationReceipt{}, err
	}
	if size > maximumConvertedHTMLBytes {
		return PublicationReceipt{}, frame.ErrCapacity
	}
	return PublicationReceipt{Digest: value.DigestOf([sha256.Size]byte(digest.Sum(nil))), Bytes: size}, nil
}

func (a *App) publicationAuthority(task Task) (Publisher, error) {
	if task.Definition.Publication == nil || a.publisher == nil || a.publisher.Identity() != task.Definition.Publication.Publisher {
		return nil, errors.New("document: original publisher is unavailable")
	}
	return a.publisher, nil
}

func (task Task) publishedReceipt() (PublicationReceipt, bool) {
	if task.State != Completed || task.Result == nil || task.Result.Publication == nil {
		return PublicationReceipt{}, false
	}
	return *task.Result.Publication, true
}

func (a *App) readPublication(ctx context.Context, id string) (_ []byte, err error) {
	work, err := a.lifetime.Enter(ctx)
	if err != nil {
		return nil, err
	}
	defer work.Finish()
	ctx = work.Context()
	task, err := a.Task(ctx, id)
	if err != nil {
		return nil, err
	}
	expected, published := task.publishedReceipt()
	if !published {
		return nil, os.ErrNotExist
	}
	publisher, err := a.publicationAuthority(task)
	if err != nil {
		return nil, err
	}
	content, err := publisher.Open(ctx, task.Definition.Publication.CommandID)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, content.Close()) }()
	// Authorize the exact bytes before the response commits its headers.
	var data bytes.Buffer
	actual, err := measurePublication(ctx, &data, content)
	if err != nil {
		return nil, err
	}
	if actual != expected {
		return nil, errors.New("document: publication contents differ from the original receipt")
	}
	return data.Bytes(), nil
}

func (a *App) stagePublication(ctx context.Context, task Task, epoch uint64, result TaskResult) error {
	result.Publication = &PublicationReceipt{Digest: value.Hash([]byte(result.Converted.HTML)), Bytes: int64(len(result.Converted.HTML))}
	result.Converted.HTML = ""
	payload := concludeTask(result, nil)
	if payload.cause != nil {
		return payload.cause
	}
	return a.owner.Update(ctx, func(ctx context.Context, tx sqlite.Executor) error {
		return changedTask(tx.ExecContext(ctx, `UPDATE document_tasks SET state=?,result=? WHERE id=? AND state=? AND run_epoch=?`,
			Publishing, payload.payload, task.Definition.ID, Unsettled, epoch))
	})
}

func (a *App) dispatchPublication(ctx context.Context, task Task, publisher Publisher, html string) (Task, error) {
	receipt, err := publisher.Publish(ctx, task.Definition.Publication.CommandID, strings.NewReader(html))
	if err != nil {
		return a.observePendingPublication(ctx, task.Definition.ID, err)
	}
	return a.confirmPublication(ctx, task.Definition.ID, receipt)
}

func (a *App) observePendingPublication(ctx context.Context, id string, cause error) (Task, error) {
	task, err := a.Task(context.WithoutCancel(ctx), id)
	return task, errors.Join(ErrTaskOutcomeUnknown, cause, err)
}

func (a *App) recoverPublication(ctx context.Context, task Task) (Task, error) {
	publisher, err := a.publicationAuthority(task)
	if err != nil {
		return task, errors.Join(ErrTaskOutcomeUnknown, err)
	}
	receipt, err := publisher.Receipt(ctx, task.Definition.Publication.CommandID)
	if err != nil {
		return task, errors.Join(ErrTaskOutcomeUnknown, err)
	}
	return a.confirmPublication(ctx, task.Definition.ID, receipt)
}

func (a *App) confirmPublication(ctx context.Context, id string, receipt PublicationReceipt) (Task, error) {
	// The original receipt has arrived. Its settlement outlives the waiter.
	var completed Task
	err := a.owner.Update(context.WithoutCancel(ctx), func(ctx context.Context, tx sqlite.Executor) error {
		record, err := scanTaskRecord(tx.QueryRowContext(ctx,
			`UPDATE document_tasks SET state=? WHERE id=? AND state=? RETURNING `+taskRecordColumns,
			Completed, id, Publishing))
		if err != nil {
			return err
		}
		task, err := record.observe(a.Store.ID())
		if err != nil {
			return err
		}
		if task.Result == nil || task.Result.Publication == nil || *task.Result.Publication != receipt {
			return sqlite.ErrConflict
		}
		completed = task
		return nil
	})
	if err != nil {
		return a.observePendingPublication(ctx, id, err)
	}
	return completed, nil
}
