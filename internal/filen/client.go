package filen

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
)

const (
	// DefaultGateway is Filen's public API.
	DefaultGateway = "https://gateway.filen.io"
	// DefaultEgest is where Filen serves the encrypted chunks.
	DefaultEgest = "https://egest.filen.io"

	fileLinkInfoPath     = "/v3/file/link/info"
	fileLinkPasswordPath = "/v3/file/link/password"
	dirLinkInfoPath      = "/v3/dir/link/info"
	dirLinkDownloadPath  = "/v3/dir/download/link"

	// baseParent is the parent the recursive listing gives the shared folder's
	// own row.
	baseParent = "base"

	// noPassword is what the API expects in the password field of a link that
	// has none. An empty string is rejected; the literal word is not.
	noPassword = "empty"
)

// ErrPasswordProtected reports a share whose link carries a password. Deriving
// the hash the API expects is not implemented, so the link fails by name rather
// than relaying a complaint about a credential that was never sent.
var ErrPasswordProtected = errors.New("password-protected links are not supported")

// ErrDownloadsDisabled reports a share whose owner has turned downloads off.
// The API still serves the chunks, so the setting is the owner's request rather
// than an access control. It is honoured the way Filen's own apps honour it.
var ErrDownloadsDisabled = errors.New("the owner has turned downloads off for this link")

// errNoData reports an API reply that claims success but carries nothing.
var errNoData = errors.New("reply carried no data")

// File is one file behind a share link: its decrypted name and size, the
// folders above it, the key its chunks are encrypted with, and where those
// chunks are served from.
type File struct {
	Name string
	// Dir names the folders between the shared folder and the file, outermost
	// first. It is empty for a file directly inside the shared folder and for
	// the file behind a file link.
	Dir     []string
	Size    int64
	Key     string
	UUID    string
	Region  string
	Bucket  string
	Chunks  int
	Version int
}

// looseInt is a size or count that not every Filen client writes as a JSON
// integer. Some write a float or a numeric string, which Filen's own SDK reads
// too, truncating a float; a negative value is still rejected.
type looseInt int64

// UnmarshalJSON reads an integer, a float or a numeric string.
func (n *looseInt) UnmarshalJSON(data []byte) error {
	text := string(data)
	var quoted string
	if json.Unmarshal(data, &quoted) == nil {
		text = strings.TrimSpace(quoted)
	}
	if i, err := strconv.ParseInt(text, 10, 64); err == nil && i >= 0 {
		*n = looseInt(i)
		return nil
	}
	// NaN fails both comparisons, so it is rejected with the negatives
	if f, err := strconv.ParseFloat(text, 64); err == nil && f >= 0 && f < math.MaxInt64 {
		*n = looseInt(f)
		return nil
	}
	return fmt.Errorf("%s is not a non-negative number", data)
}

// Path is where the file sits beneath the shared folder, with its folders
// joined by forward slashes. It names the file in progress and errors; the
// name and each folder are checked separately before anything is written.
func (f File) Path() string {
	return path.Join(append(slices.Clone(f.Dir), f.Name)...)
}

// downloadSetting is the owner's "allow downloads" setting on a link. Its zero
// value allows them, which is what a reply without the field means. The info
// replies send a boolean and the status reply sends 0 or 1, so both are read.
type downloadSetting struct{ disabled bool }

// UnmarshalJSON reads true, false, 1 or 0. A null leaves the setting as it was,
// as the encoding/json convention for Unmarshalers asks.
func (d *downloadSetting) UnmarshalJSON(data []byte) error {
	switch string(data) {
	case "true", "1":
		d.disabled = false
	case "false", "0":
		d.disabled = true
	case "null":
	default:
		return fmt.Errorf("download setting %s is not a boolean, 0 or 1", data)
	}
	return nil
}

// location says where a file's chunks live, in the shape every reply uses.
type location struct {
	UUID    string   `json:"uuid"`
	Region  string   `json:"region"`
	Bucket  string   `json:"bucket"`
	Chunks  looseInt `json:"chunks"`
	Version int      `json:"version"`
}

// file completes a location with the metadata that had to be decrypted first.
func (l location) file(name string, size int64, key string) File {
	return File{
		Name:    name,
		Size:    size,
		Key:     key,
		UUID:    l.UUID,
		Region:  l.Region,
		Bucket:  l.Bucket,
		Chunks:  int(l.Chunks),
		Version: l.Version,
	}
}

// Client fetches and decrypts the files behind Filen public share links.
type Client struct {
	http      *http.Client
	gateway   string
	egest     string
	chunkSize int64
}

// New builds a Client that reads shares through the given gateway and egest
// base URLs. They are arguments rather than constants so a test can drive the
// whole protocol through httptest without touching the network.
func New(httpClient *http.Client, gateway, egest string) *Client {
	return &Client{
		http:      httpClient,
		gateway:   gateway,
		egest:     egest,
		chunkSize: protocolChunkSize,
	}
}

// Files lists every file the link reaches, with its metadata decrypted. A
// folder link lists every file in the folder and its subfolders, each with the
// folders above it.
//
// A file whose metadata cannot be read, or that cannot be placed beneath the
// shared folder, is left out and reported in the returned error, alongside the
// files that could be read. So is a folder whose name cannot be read, once,
// with everything beneath it left out. A failure that stops the listing as a
// whole returns no files.
func (c *Client) Files(ctx context.Context, link Link) ([]File, error) {
	if link.Kind == FileLink {
		return c.linkedFile(ctx, link)
	}
	return c.folderFiles(ctx, link)
}

// linkedFile reads a file link, whose key is the file's own key and unlocks
// each metadata field separately.
func (c *Client) linkedFile(ctx context.Context, link Link) ([]File, error) {
	var info struct {
		location
		Name        string          `json:"name"`
		Size        string          `json:"size"`
		DownloadBtn downloadSetting `json:"downloadBtn"`
	}
	body := map[string]string{"uuid": link.UUID, "password": noPassword}
	if err := c.post(ctx, fileLinkInfoPath, body, &info); err != nil {
		// The API rejects the absent password without saying that is what was
		// missing, so ask the endpoint that does say before relaying a message
		// the user cannot act on.
		if c.needsPassword(ctx, link.UUID) {
			return nil, fmt.Errorf("file link %q: %w", link.UUID, ErrPasswordProtected)
		}
		return nil, err
	}
	if info.DownloadBtn.disabled {
		return nil, fmt.Errorf("file link %q: %w", link.UUID, ErrDownloadsDisabled)
	}
	name, err := decryptMetadata(info.Name, link.Key)
	if err != nil {
		return nil, fmt.Errorf("file link %q: name: %w", link.UUID, err)
	}
	sizeText, err := decryptMetadata(info.Size, link.Key)
	if err != nil {
		return nil, fmt.Errorf("file link %q: size: %w", link.UUID, err)
	}
	size, err := strconv.ParseInt(string(sizeText), 10, 64)
	if err != nil {
		return nil, fmt.Errorf("file link %q: size %q: %w", link.UUID, sizeText, err)
	}
	return []File{info.location.file(string(name), size, link.Key)}, nil
}

// needsPassword reports whether a file link is password-protected. It runs only
// on a path that has already failed, so a failure here leaves the original
// error to be reported rather than replacing it with one about the diagnosis.
func (c *Client) needsPassword(ctx context.Context, uuid string) bool {
	var status struct {
		HasPassword bool `json:"hasPassword"`
	}
	if err := c.post(ctx, fileLinkPasswordPath, map[string]string{"uuid": uuid}, &status); err != nil {
		return false
	}
	return status.HasPassword
}

// folderFiles reads a folder link, whose key unlocks one JSON blob per file
// that carries the file's own key.
func (c *Client) folderFiles(ctx context.Context, link Link) ([]File, error) {
	var root struct {
		Parent      string          `json:"parent"`
		Metadata    string          `json:"metadata"`
		HasPassword bool            `json:"hasPassword"`
		DownloadBtn downloadSetting `json:"downloadBtn"`
	}
	if err := c.post(ctx, dirLinkInfoPath, map[string]string{"uuid": link.UUID}, &root); err != nil {
		return nil, err
	}
	if root.HasPassword {
		return nil, fmt.Errorf("folder link %q: %w", link.UUID, ErrPasswordProtected)
	}
	if root.DownloadBtn.disabled {
		return nil, fmt.Errorf("folder link %q: %w", link.UUID, ErrDownloadsDisabled)
	}
	// The folder's own metadata is sealed with the same key as its files'.
	// Opening it first fails a wrong key once, here, rather than once for
	// every file below, where each failure is reported and skipped.
	if _, err := decryptMetadata(root.Metadata, link.Key); err != nil {
		return nil, fmt.Errorf("folder link %q: %w", link.UUID, err)
	}
	var listing struct {
		Folders []struct {
			UUID   string `json:"uuid"`
			Name   string `json:"name"`
			Parent string `json:"parent"`
		} `json:"folders"`
		Files []struct {
			location
			Parent   string `json:"parent"`
			Metadata string `json:"metadata"`
		} `json:"files"`
	}
	// The recursive endpoint, rather than the one Filen's web app pages
	// through a folder at a time with, returns everything beneath the link in
	// one reply.
	body := map[string]any{"uuid": link.UUID, "password": noPassword, "parent": root.Parent, "skipCache": false}
	if err := c.post(ctx, dirLinkDownloadPath, body, &listing); err != nil {
		return nil, err
	}
	var failures []error
	tree := folderTree{root: root.Parent, folders: make(map[string]folderRow, len(listing.Folders))}
	for _, row := range listing.Folders {
		if row.Parent == baseParent {
			continue
		}
		name, err := folderName(row.Name, link.Key)
		if err != nil {
			failures = append(failures, fmt.Errorf("folder link %q: folder %q: %w", link.UUID, row.UUID, err))
		}
		tree.folders[row.UUID] = folderRow{name: name, parent: row.Parent, unreadable: err != nil}
	}
	files := make([]File, 0, len(listing.Files))
	for _, record := range listing.Files {
		dir, err := tree.path(record.Parent)
		if errors.Is(err, errUnreadableFolder) {
			// Already reported once, for the folder
			continue
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("folder link %q: file %q: %w", link.UUID, record.UUID, err))
			continue
		}
		blob, err := decryptMetadata(record.Metadata, link.Key)
		if err != nil {
			failures = append(failures, fmt.Errorf("folder link %q: file %q: %w", link.UUID, record.UUID, err))
			continue
		}
		var metadata struct {
			Name string   `json:"name"`
			Size looseInt `json:"size"`
			Key  string   `json:"key"`
		}
		if err := json.Unmarshal(blob, &metadata); err != nil {
			failures = append(failures, fmt.Errorf("folder link %q: file %q: metadata: %w", link.UUID, record.UUID, err))
			continue
		}
		file := record.location.file(metadata.Name, int64(metadata.Size), metadata.Key)
		file.Dir = dir
		files = append(files, file)
	}
	return files, errors.Join(failures...)
}

// folderName decrypts a folder's metadata, a JSON blob sealed with the link
// key, and returns the name in it.
func folderName(metadata, key string) (string, error) {
	blob, err := decryptMetadata(metadata, key)
	if err != nil {
		return "", err
	}
	var folder struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(blob, &folder); err != nil {
		return "", fmt.Errorf("metadata: %w", err)
	}
	return folder.Name, nil
}

// errUnreadableFolder reports a file beneath a folder whose name could not be
// read, which has already been reported for the folder itself.
var errUnreadableFolder = errors.New("beneath a folder whose name cannot be read")

// folderRow is one folder of a recursive listing, other than the shared one.
type folderRow struct {
	name       string
	parent     string
	unreadable bool
}

// folderTree places the rows of a recursive listing beneath the shared folder.
type folderTree struct {
	root    string
	folders map[string]folderRow
}

// path returns the names of the folders from the shared folder down to the
// folder uuid, outermost first.
//
// The chain of parents comes from the server, so it is checked rather than
// trusted: one that leaves the listing, or loops, is an error rather than a
// file placed somewhere it was never shared from.
func (t folderTree) path(uuid string) ([]string, error) {
	var names []string
	for uuid != t.root {
		// A chain longer than there are folders has visited one twice
		if len(names) > len(t.folders) {
			return nil, errors.New("folder parents loop")
		}
		row, ok := t.folders[uuid]
		if !ok {
			return nil, fmt.Errorf("parent %q is not in the share", uuid)
		}
		if row.unreadable {
			return nil, errUnreadableFolder
		}
		names = append(names, row.name)
		uuid = row.parent
	}
	slices.Reverse(names)
	return names, nil
}

// post calls one gateway endpoint and decodes the data field of its reply
// into out, retrying a failure that a further attempt could plausibly clear.
// Every endpoint filenget calls only reads, so a repeated request is safe.
func (c *Client) post(ctx context.Context, path string, body, out any) error {
	payload, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("encode request for %q: %w", path, err)
	}
	var data json.RawMessage
	err = withRetries(ctx, fmt.Sprintf("post %q", path), func() (bool, error) {
		var retryable bool
		var err error
		data, retryable, err = c.postOnce(ctx, path, payload)
		return retryable, err
	})
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("decode reply from %q: %w", path, err)
	}
	return nil
}

// postOnce makes one call to a gateway endpoint and returns the data field of
// its reply, reporting whether a failure is one a further attempt could clear.
// A dropped connection is, and so is a server-side error or a 429 whose body is
// not the API's envelope.
//
// A reply in the envelope is never retried, whatever its status code. It is
// the API's own answer, such as a dead link, and asking again cannot change it.
func (c *Client) postOnce(ctx context.Context, path string, payload []byte) (json.RawMessage, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.gateway+path, bytes.NewReader(payload))
	if err != nil {
		return nil, false, fmt.Errorf("build request for %q: %w", path, err)
	}
	req.Header.Set("Content-Type", "application/json")

	response, err := c.http.Do(req)
	if err != nil {
		// A cancelled run is not a transient failure: retrying it would wait
		// out the backoff only to fail the same way.
		return nil, ctx.Err() == nil, fmt.Errorf("post %q: %w", path, err)
	}
	defer response.Body.Close()

	reply, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, ctx.Err() == nil, fmt.Errorf("read reply from %q: %w", path, err)
	}
	var envelope struct {
		Status  bool            `json:"status"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	// Decode before looking at the status code: the API reports a dead or
	// unknown link in this envelope, and its message says more than the code.
	if err := json.Unmarshal(reply, &envelope); err != nil {
		retryable := response.StatusCode >= http.StatusInternalServerError ||
			response.StatusCode == http.StatusTooManyRequests
		return nil, retryable, fmt.Errorf("post %q: http %s: %w", path, response.Status, err)
	}
	if !envelope.Status {
		return nil, false, fmt.Errorf("post %q: %s", path, envelope.Message)
	}
	// A success carrying no data would otherwise reach the caller as a complaint
	// about truncated JSON, which names neither the endpoint nor what was wrong.
	if len(envelope.Data) == 0 || bytes.Equal(envelope.Data, []byte("null")) {
		return nil, false, fmt.Errorf("post %q: %w", path, errNoData)
	}
	return envelope.Data, false, nil
}
