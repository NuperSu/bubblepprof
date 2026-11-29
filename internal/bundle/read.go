package bundle

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

// Bundle is an opened capture artifact ready for analysis.
type Bundle struct {
	Meta     Meta
	Profiles map[string][]byte
	// HeapDumpPath is the heap dump extracted to a temp file (removed
	// by Close).
	HeapDumpPath string
	// Segments serves the saved read-only segments as an
	// addrspace.Reader; nil when the bundle carries no rodata snapshot.
	Segments *SegmentsReader
	// Warnings to append to analysis diagnostics: the bundle's own
	// warnings plus the standard literal-label phrasing when the rodata
	// snapshot is absent or partial.
	Warnings []string
}

// Close removes the extracted heap dump temp file. Safe to call
// multiple times.
func (b *Bundle) Close() error {
	if b == nil || b.HeapDumpPath == "" {
		return nil
	}
	err := os.Remove(b.HeapDumpPath)
	b.HeapDumpPath = ""
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// ReaderOptions bounds members retained in memory. Zero selects the default.
// Heap dumps are streamed to disk and are not subject to these limits.
type ReaderOptions struct {
	MaxProfileBytes      int64 // aggregate standard profiles; default 64 MiB
	MaxRodataBytes       int64 // aggregate segment bytes; default 256 MiB
	MaxMetadataBytes     int64 // meta.json; default 16 MiB
	MaxSegmentIndexBytes int64 // rodata/segments.json; default 16 MiB
}

const (
	DefaultMaxMetadataBytes     = 16 << 20
	DefaultMaxSegmentIndexBytes = 16 << 20
)

// Open reads a bundle tar in a single pass. Member order is not
// significant; unknown members are ignored for forward compatibility.
// Callers must Close the returned Bundle.
func Open(r io.Reader) (*Bundle, error) {
	return OpenWithOptions(r, ReaderOptions{})
}

// OpenWithOptions reads a bundle with configurable in-memory member limits.
func OpenWithOptions(r io.Reader, opts ReaderOptions) (*Bundle, error) {
	return OpenContext(context.Background(), r, opts)
}

// OpenContext reads a bundle and checks cancellation between archive reads.
// An interrupted extraction removes the temporary heap dump.
func OpenContext(ctx context.Context, r io.Reader, opts ReaderOptions) (*Bundle, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if opts.MaxProfileBytes < 0 || opts.MaxRodataBytes < 0 || opts.MaxMetadataBytes < 0 || opts.MaxSegmentIndexBytes < 0 {
		return nil, fmt.Errorf("bundle: reader limits must be non-negative")
	}
	if opts.MaxRodataBytes == 0 {
		opts.MaxRodataBytes = DefaultMaxRodataBytes
	}
	if opts.MaxMetadataBytes == 0 {
		opts.MaxMetadataBytes = DefaultMaxMetadataBytes
	}
	if opts.MaxSegmentIndexBytes == 0 {
		opts.MaxSegmentIndexBytes = DefaultMaxSegmentIndexBytes
	}
	if opts.MaxProfileBytes == 0 {
		opts.MaxProfileBytes = DefaultMaxProfileBytes
	}
	profiles := map[string][]byte{}
	var profileBytes int64
	seen := make(map[string]bool)
	var rodataBytes int64
	var (
		meta     *Meta
		infos    []SegmentInfo
		segData  = map[string][]byte{}
		dumpPath string
	)
	defer func() {
		if dumpPath != "" {
			_ = os.Remove(dumpPath)
		}
	}()

	tr := tar.NewReader(contextReader{ctx: ctx, r: r})
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("bundle: read tar: %w", err)
		}
		isSegment := strings.HasPrefix(hdr.Name, segmentMemberPrefix) && strings.HasSuffix(hdr.Name, segmentMemberSuffix)
		recognized := hdr.Name == MetaMember || hdr.Name == SegmentsMember || hdr.Name == HeapDumpMember || isSegment || profileKind(hdr.Name) != ""
		if recognized {
			if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA {
				return nil, fmt.Errorf("bundle: %s is not a regular member", hdr.Name)
			}
			if seen[hdr.Name] {
				return nil, fmt.Errorf("bundle: duplicate %s member", hdr.Name)
			}
			seen[hdr.Name] = true
			limit := int64(0)
			switch {
			case hdr.Name == MetaMember:
				limit = opts.MaxMetadataBytes
			case hdr.Name == SegmentsMember:
				limit = opts.MaxSegmentIndexBytes
			case profileKind(hdr.Name) != "":
				limit = opts.MaxProfileBytes - profileBytes
			case isSegment:
				limit = opts.MaxRodataBytes - rodataBytes
			}
			if hdr.Name != HeapDumpMember {
				overPlatformBound := uint64(hdr.Size) > uint64(^uint(0)>>1)
				if hdr.Size > limit || overPlatformBound {
					if isSegment && !overPlatformBound {
						return nil, fmt.Errorf("bundle: %s size %d exceeds limit %d remaining of the %d-byte rodata budget (adjust --max-rodata-bytes)", hdr.Name, hdr.Size, limit, opts.MaxRodataBytes)
					}
					return nil, fmt.Errorf("bundle: %s size %d exceeds limit %d or platform allocation bound", hdr.Name, hdr.Size, limit)
				}
			}
			if profileKind(hdr.Name) != "" {
				profileBytes += hdr.Size
			}
			if isSegment {
				rodataBytes += hdr.Size
			}
		}
		switch {
		case hdr.Name == MetaMember:
			var m Meta
			if err := decodeSingleJSON(tr, &m); err != nil {
				return nil, fmt.Errorf("bundle: parse %s: %w", MetaMember, err)
			}
			meta = &m
		case hdr.Name == SegmentsMember:
			if err := decodeSingleJSON(tr, &infos); err != nil {
				return nil, fmt.Errorf("bundle: parse %s: %w", SegmentsMember, err)
			}
		case hdr.Name == HeapDumpMember:
			f, err := os.CreateTemp("", "bubblepprof-bundle-*.heap")
			if err != nil {
				return nil, fmt.Errorf("bundle: create heap dump temp file: %w", err)
			}
			dumpPath = f.Name()
			_, copyErr := io.Copy(f, tr)
			closeErr := f.Close()
			if copyErr != nil || closeErr != nil {
				return nil, fmt.Errorf("bundle: extract %s: %w", HeapDumpMember, errors.Join(copyErr, closeErr))
			}
		case profileKind(hdr.Name) != "":
			data, err := io.ReadAll(tr)
			if err != nil {
				return nil, fmt.Errorf("bundle: read profile: %w", err)
			}
			profiles[hdr.Name] = data
		case isSegment:
			data, err := io.ReadAll(tr)
			if err != nil {
				return nil, fmt.Errorf("bundle: read %s: %w", hdr.Name, err)
			}
			segData[hdr.Name] = data
		default:
			// Unknown member: ignore (forward compatibility).
		}
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if meta == nil {
		return nil, fmt.Errorf("bundle: missing %s member", MetaMember)
	}
	if meta.FormatVersion <= 0 {
		return nil, fmt.Errorf("bundle: missing or invalid format_version")
	}
	if meta.FormatVersion > FormatVersion {
		return nil, fmt.Errorf("bundle: format version %d is newer than this bubblepprof (supports up to %d)", meta.FormatVersion, FormatVersion)
	}
	if dumpPath == "" {
		return nil, fmt.Errorf("bundle: missing %s member", HeapDumpMember)
	}

	b := &Bundle{Profiles: profiles, Meta: *meta, HeapDumpPath: dumpPath}
	b.Warnings = append(b.Warnings, meta.Warnings...)

	if len(infos) > 0 {
		data := make([][]byte, len(infos))
		for i, info := range infos {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			d, ok := segData[info.Member]
			if !ok {
				return nil, fmt.Errorf("bundle: %s references missing member %s", SegmentsMember, info.Member)
			}
			data[i] = d
		}
		sr, err := NewSegmentsReader(infos, data)
		if err != nil {
			return nil, err
		}
		b.Segments = sr
	}

	// When the rodata snapshot is absent or partial, surface the same
	// literal-label phrasing the in-process endpoint uses so
	// string_missing diagnostics read identically in both modes.
	switch meta.Rodata.Status {
	case RodataOK:
		if b.Segments == nil {
			// Defensive: a writer should report "unavailable" instead of
			// an empty "ok" snapshot, but a string_missing failure must
			// always come with an explanation.
			b.Warnings = append(b.Warnings, rodataWarning("process memory reader unavailable", "bundle contains no rodata segments"))
		}
	case RodataDisabled:
		b.Warnings = append(b.Warnings, "process memory reader disabled by options; literal pprof label strings may be unrecoverable")
	case RodataTruncated:
		b.Warnings = append(b.Warnings, rodataWarning("rodata snapshot truncated", meta.Rodata.Reason))
	default: // RodataUnavailable and anything unrecognized
		b.Warnings = append(b.Warnings, rodataWarning("process memory reader unavailable", meta.Rodata.Reason))
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dumpPath = "" // The returned bundle owns the extracted file.
	return b, nil
}

type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	const chunkSize = 64 << 10
	return r.r.Read(p[:min(len(p), chunkSize)])
}

func rodataWarning(prefix, reason string) string {
	if reason != "" {
		prefix += ": " + reason
	}
	return prefix + "; literal pprof label strings may be unrecoverable"
}
