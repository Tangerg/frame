package document

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/runtime/sqlite"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

type PublicationIntent struct {
	Publisher framevalue.Digest `json:"publisher"`
	CommandID framevalue.Digest `json:"commandId"`
}

type PublicationReceipt struct {
	Digest framevalue.Digest `json:"digest"`
	Bytes  int64             `json:"bytes"`
}

var ErrPublicationRefused = errors.New("document: a document with diagnostics is not published")

type Publisher interface {
	Identity() framevalue.Digest
	Publish(context.Context, framevalue.Digest, io.Reader) (PublicationReceipt, error)
	Receipt(context.Context, framevalue.Digest) (PublicationReceipt, error)
	Open(context.Context, framevalue.Digest) (io.ReadCloser, error)
}

type PublicationStore struct {
	root     *os.Root
	identity framevalue.Digest
}

func OpenPublicationStore(directory string) (*PublicationStore, error) {
	if directory == "" {
		return nil, fmt.Errorf("%w: the publication store needs a directory", frame.ErrInvalid)
	}
	path, err := filepath.Abs(directory)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(path, privateDirectoryMode); err != nil {
		return nil, err
	}
	root, err := openDirectory(path)
	if err != nil {
		return nil, err
	}
	store := &PublicationStore{root: root}
	store.identity, err = store.loadIdentity()
	if err != nil {
		return nil, errors.Join(err, root.Close())
	}
	return store, nil
}

func (s *PublicationStore) loadIdentity() (_ framevalue.Digest, err error) {
	const name = ".frame-publisher"
	var seed [32]byte
	file, _, err := openRegularIn(s.root, name)
	if errors.Is(err, os.ErrNotExist) {
		if _, err := rand.Read(seed[:]); err != nil {
			return framevalue.Digest{}, err
		}
		_, err = s.write(context.Background(), bytes.NewReader(seed[:]), func(staged string) error {
			err := s.publish(staged, name)
			if errors.Is(err, os.ErrExist) {
				return nil
			}
			return err
		})
		if err != nil {
			return framevalue.Digest{}, err
		}
		file, _, err = openRegularIn(s.root, name)
	}
	if err != nil {
		return framevalue.Digest{}, err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	if _, err := io.ReadFull(file, seed[:]); err != nil {
		return framevalue.Digest{}, fmt.Errorf("document: read %s: %w", name, err)
	}
	if err := requireEnd(file); err != nil {
		return framevalue.Digest{}, err
	}
	return framevalue.Hash(seed[:]), s.confirmPublication(name)
}

func (s *PublicationStore) Identity() framevalue.Digest { return s.identity }

func (s *PublicationStore) Close() error { return s.root.Close() }

func (s *PublicationStore) Publish(ctx context.Context, id framevalue.Digest, content io.Reader) (PublicationReceipt, error) {
	if err := id.Validate(); err != nil {
		return PublicationReceipt{}, err
	}
	return s.write(ctx, content, func(staged string) error { return s.publish(staged, publicationFile(id)) })
}

func (s *PublicationStore) write(ctx context.Context, content io.Reader, commit func(string) error) (_ PublicationReceipt, err error) {
	staged := ".publishing-" + rand.Text()
	file, err := s.root.OpenFile(staged, os.O_WRONLY|os.O_CREATE|os.O_EXCL, privateFileMode)
	if err != nil {
		return PublicationReceipt{}, err
	}
	defer func() {
		if cleanup := s.root.Remove(staged); !errors.Is(cleanup, os.ErrNotExist) {
			err = errors.Join(err, cleanup)
		}
	}()
	receipt, err := measurePublication(ctx, file, content)
	if err == nil {
		err = file.Sync()
	}
	if err := errors.Join(err, file.Close(), frame.ContextError(ctx)); err != nil {
		return PublicationReceipt{}, err
	}
	if err := commit(staged); err != nil {
		return PublicationReceipt{}, err
	}
	return receipt, nil
}

func (s *PublicationStore) Open(ctx context.Context, id framevalue.Digest) (io.ReadCloser, error) {
	if err := id.Validate(); err != nil {
		return nil, err
	}
	if err := frame.ContextError(ctx); err != nil {
		return nil, err
	}
	file, _, err := openRegularIn(s.root, publicationFile(id))
	if err != nil {
		return nil, err
	}
	return file, nil
}

func (s *PublicationStore) Receipt(ctx context.Context, id framevalue.Digest) (_ PublicationReceipt, err error) {
	file, err := s.Open(ctx, id)
	if err != nil {
		return PublicationReceipt{}, err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	receipt, err := measurePublication(ctx, io.Discard, file)
	if err != nil {
		return PublicationReceipt{}, err
	}
	return receipt, s.confirmPublication(publicationFile(id))
}

func publicationFile(id framevalue.Digest) string { return id.String() + ".html" }

func measurePublication(ctx context.Context, output io.Writer, input io.Reader) (PublicationReceipt, error) {
	digest := framevalue.NewDigester()
	size, err := copyBounded(ctx, io.MultiWriter(output, digest), input, maximumConvertedHTMLBytes, nil)
	if err != nil {
		return PublicationReceipt{}, err
	}
	return PublicationReceipt{Digest: digest.Digest(), Bytes: size}, nil
}

func (a App) publicationAuthority(task Task) (Publisher, error) {
	if task.Definition.Publication == nil || a.publisher == nil || a.publisher.Identity() != task.Definition.Publication.Publisher {
		return nil, fmt.Errorf("%w: the task needs the publisher it was queued with", framehost.ErrUnavailable)
	}
	return a.publisher, nil
}

func (task Task) publishedReceipt() (PublicationReceipt, bool) {
	if task.State != Completed || task.Result == nil || task.Result.Publication == nil {
		return PublicationReceipt{}, false
	}
	return *task.Result.Publication, true
}

func (a App) readPublication(ctx context.Context, id string) (_ []byte, err error) {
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
		return nil, fmt.Errorf("document: the task %s has published nothing: %w", id, os.ErrNotExist)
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
	var data bytes.Buffer
	actual, err := measurePublication(ctx, &data, content)
	if err != nil {
		return nil, err
	}
	if actual != expected {
		return nil, errors.New("document: the published file does not match its receipt")
	}
	return data.Bytes(), nil
}

func (a App) stagePublication(ctx context.Context, task Task, epoch uint64, result TaskResult) error {
	result.Publication = &PublicationReceipt{Digest: framevalue.Hash([]byte(result.Converted.HTML)), Bytes: int64(len(result.Converted.HTML))}
	result.Converted.HTML = ""
	payload, err := encodeTaskResult(result)
	if err != nil {
		return err
	}
	return a.owner.Update(ctx, func(ctx context.Context, tx sqlite.Executor) error {
		return changedTask(tx.ExecContext(ctx, `UPDATE document_tasks SET state=?,result=? WHERE id=? AND state=? AND run_epoch=?`,
			Publishing, payload, task.Definition.ID, Unsettled, epoch))
	})
}

func (a App) dispatchPublication(ctx context.Context, task Task, publisher Publisher, html string) (Task, error) {
	receipt, err := publisher.Publish(ctx, task.Definition.Publication.CommandID, strings.NewReader(html))
	if err != nil {
		return a.observePendingPublication(ctx, task.Definition.ID, err)
	}
	return a.confirmPublication(ctx, task.Definition.ID, receipt)
}

func (a App) observePendingPublication(ctx context.Context, id string, cause error) (Task, error) {
	task, err := a.Task(context.WithoutCancel(ctx), id)
	return task, errors.Join(fmt.Errorf("%w: %w", ErrTaskOutcomeUnknown, cause), err)
}

func (a App) recoverPublication(ctx context.Context, task Task) (Task, error) {
	publisher, err := a.publicationAuthority(task)
	if err != nil {
		return task, fmt.Errorf("%w: %w", ErrTaskOutcomeUnknown, err)
	}
	receipt, err := publisher.Receipt(ctx, task.Definition.Publication.CommandID)
	if err != nil {
		return task, fmt.Errorf("%w: %w", ErrTaskOutcomeUnknown, err)
	}
	return a.confirmPublication(ctx, task.Definition.ID, receipt)
}

func (a App) confirmPublication(ctx context.Context, id string, receipt PublicationReceipt) (Task, error) {
	var completed Task
	err := a.owner.Update(context.WithoutCancel(ctx), func(ctx context.Context, tx sqlite.Executor) error {
		record, err := scanTaskRecord(tx.QueryRowContext(ctx,
			`UPDATE document_tasks SET state=? WHERE id=? AND state=? RETURNING `+taskRecordColumns,
			Completed, id, Publishing))
		if err != nil {
			return err
		}
		task, err := record.observe(a.store.ID())
		if err != nil {
			return err
		}
		if task.Result == nil || task.Result.Publication == nil || *task.Result.Publication != receipt {
			return fmt.Errorf("%w: the published file is not the result of the task %s", sqlite.ErrConflict, id)
		}
		completed = task
		return nil
	})
	if err != nil {
		return a.observePendingPublication(ctx, id, err)
	}
	return completed, nil
}
