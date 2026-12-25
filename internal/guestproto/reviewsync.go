package guestproto

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// Host versions for a running sandbox in review mode.
//
// After an apply, the upper layer keeps the entries that apply copied to
// the host. They hide the host files, so a later change on the host does
// not show in the sandbox until the next start removes them (see
// ReviewPrune). OpReviewSync closes this gap: the daemon sends the host
// version of such a file, and the guest agent writes it in the workspace,
// but only while the sandbox still has the version that apply knew.
//
// The stream of OpReviewSync: an OK Response frame, then batches of files.
// For each file of a batch, the daemon sends one ReviewSync frame and
// ReviewSync.Size raw bytes. After the last file of the batch, the guest sends
// one ReviewSynced frame for each file, in the same order. The daemon closes
// the stream after the last batch. The files come in batches because the guest
// can need a long time to look for the programs that write them, and one look
// serves a batch.

const (
	// OpReviewSync writes the host version of applied files in the
	// workspace of a running sandbox. Feature: FeatureReviewSync.
	OpReviewSync = "review.sync"
	// FeatureReviewSync is the feature of OpReviewSync.
	FeatureReviewSync = "review-sync"
	// MaxReviewSyncBytes is the largest size of a file of OpReviewSync.
	MaxReviewSyncBytes int64 = 8 << 20
	// MaxReviewSyncBatch and MaxReviewSyncBatchBytes limit the files of one
	// batch and their content.
	MaxReviewSyncBatch            = 64
	MaxReviewSyncBatchBytes int64 = 2 * MaxReviewSyncBytes
)

// ReviewSync is one file of an OpReviewSync stream.
type ReviewSync struct {
	// Path is relative to the workspace.
	Path string `json:"path"`
	// Have is the hex SHA-256 of the file that the sandbox must still have
	// at Path. It is empty when the sandbox must have no entry there.
	Have string `json:"have,omitempty"`
	// Remove tells that the host has no entry at Path any more: the guest
	// removes the file. The other fields are then empty.
	Remove bool `json:"remove,omitempty"`
	// SHA256 and Size are the hex SHA-256 and the size of the host file.
	SHA256 string `json:"sha256,omitempty"`
	Size   int64  `json:"size,omitempty"`
	// Mode holds the permission bits of the host file (0777). Zero means
	// that the sandbox keeps the mode of its file.
	Mode uint32 `json:"mode,omitempty"`
	// Time is the modification time of the host file in Unix nanoseconds.
	Time int64 `json:"time,omitempty"`
	// More tells that the batch has another file after this one.
	More bool `json:"more,omitempty"`
}

// ReviewSyncFile is one item of an OpReviewSync stream with the content of its
// file.
type ReviewSyncFile struct {
	Item ReviewSync
	Data []byte
}

// Results of ReviewSynced.
const (
	// SyncDone tells that the sandbox has the host version now.
	SyncDone = "done"
	// SyncChanged tells that the sandbox has another version than
	// ReviewSync.Have, so the guest agent changed nothing.
	SyncChanged = "changed"
	// SyncBusy tells that a program in the sandbox has the file open for
	// writing, so the guest agent changed nothing.
	SyncBusy = "busy"
	// SyncFailed tells that the guest agent could not write the file. The
	// guest log tells why.
	SyncFailed = "failed"
)

// ReviewSynced is the answer of the guest to one ReviewSync. The data is
// untrusted.
type ReviewSynced struct {
	// Result is SyncDone, SyncChanged, SyncBusy or SyncFailed.
	Result string `json:"result"`
}

// CheckReviewSync checks one item of an OpReviewSync stream.
func CheckReviewSync(s ReviewSync) error {
	if _, err := CleanReviewPath(s.Path); err != nil {
		return err
	}
	switch {
	case s.Have != "" && !isReviewDigest(s.Have):
		return errors.New("the SHA-256 of the sandbox file is not valid")
	case s.Remove && (s.Have == "" || s.SHA256 != "" || s.Size != 0 || s.Mode != 0 || s.Time != 0):
		return errors.New("a removal has other fields than the path and the SHA-256 of the sandbox file")
	case !s.Remove && !isReviewDigest(s.SHA256):
		return errors.New("the SHA-256 of the host file is not valid")
	case s.Size < 0 || s.Size > MaxReviewSyncBytes:
		return fmt.Errorf("the size of the host file is not from 0 to %d bytes", MaxReviewSyncBytes)
	case s.Mode&^0o777 != 0:
		return errors.New("the mode has more than the permission bits")
	}
	return nil
}

// WriteReviewSync writes one item and data, the content of its file.
func WriteReviewSync(w io.Writer, s ReviewSync, data []byte) error {
	if err := CheckReviewSync(s); err != nil {
		return err
	}
	if int64(len(data)) != s.Size {
		return fmt.Errorf("the content has %d bytes, but the item has %d", len(data), s.Size)
	}
	if err := writeJSON(w, s); err != nil {
		return err
	}
	_, err := w.Write(data)
	return err
}

// ReadReviewSync reads one item and the content of its file. It returns
// io.EOF when the stream ends before the item.
func ReadReviewSync(r io.Reader) (ReviewSync, []byte, error) {
	var s ReviewSync
	if err := readJSON(r, &s); err != nil {
		return ReviewSync{}, nil, err
	}
	if err := CheckReviewSync(s); err != nil {
		return ReviewSync{}, nil, err
	}
	data := make([]byte, s.Size)
	if _, err := io.ReadFull(r, data); err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return ReviewSync{}, nil, err
	}
	return s, data, nil
}

// WriteReviewSyncBatch writes the files as one batch.
func WriteReviewSyncBatch(w io.Writer, files []ReviewSyncFile) error {
	for i, f := range files {
		f.Item.More = i < len(files)-1
		if err := WriteReviewSync(w, f.Item, f.Data); err != nil {
			return err
		}
	}
	return nil
}

// ReadReviewSyncBatch reads one batch. It returns io.EOF when the stream ends
// before the batch.
func ReadReviewSyncBatch(r io.Reader) ([]ReviewSyncFile, error) {
	var files []ReviewSyncFile
	size := int64(0)
	for {
		s, data, err := ReadReviewSync(r)
		if err != nil {
			if len(files) > 0 && errors.Is(err, io.EOF) {
				err = io.ErrUnexpectedEOF
			}
			return nil, err
		}
		files = append(files, ReviewSyncFile{Item: s, Data: data})
		size += s.Size
		switch {
		case len(files) > MaxReviewSyncBatch:
			return nil, fmt.Errorf("a batch has more than %d files", MaxReviewSyncBatch)
		case size > MaxReviewSyncBatchBytes:
			return nil, fmt.Errorf("a batch has more than %d bytes", MaxReviewSyncBatchBytes)
		case !s.More:
			return files, nil
		}
	}
}

// ReadReviewSynced reads the answer of the guest to one item. A result that
// it does not know is SyncFailed. The errors do not quote the frame.
func ReadReviewSynced(r io.Reader) (ReviewSynced, error) {
	b, err := readFrame(r)
	if err != nil {
		return ReviewSynced{}, err
	}
	var s ReviewSynced
	if json.Unmarshal(b, &s) != nil {
		return ReviewSynced{}, errors.New("the answer to a host version is not valid JSON")
	}
	switch s.Result {
	case SyncDone, SyncChanged, SyncBusy:
		return s, nil
	}
	return ReviewSynced{Result: SyncFailed}, nil
}
