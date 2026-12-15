package main

import (
	"sync"
	"syscall"
	"time"

	"github.com/hanwen/go-fuse/v2/fuse"
	"setbang.org/onetreefs"
)

type OneTreeFileSystem struct {
	fuse.RawFileSystem
	snap       *onetreefs.Snapshot
	nextFh     uint64
	dirHandles map[uint64]*onetreefs.DirKV
	lock       sync.Mutex
}

func (fs *OneTreeFileSystem) Lookup(
	cancel <-chan struct{},
	header *fuse.InHeader,
	name string,
	out *fuse.EntryOut) (status fuse.Status) {
	if len(name) > 255 {
		return fuse.Status(syscall.ENAMETOOLONG)
	}
	dkv, err := fs.GetDirEnt(header.NodeId, name)
	out.AttrValid = 86400
	out.EntryValid = 86400
	if err != 0 {
		return err
	}
	if dkv == nil {
		return fuse.ENOENT
	}
	out.NodeId = dkv.FileInode
	attr, err := fs.RawGetAttr(dkv.FileInode)
	if err != 0 {
		return err
	}
	out.Attr = *attr
	out.Generation = 0
	return fuse.OK
}

func (fs *OneTreeFileSystem) GetAttr(
	cancel <-chan struct{},
	input *fuse.GetAttrIn,
	out *fuse.AttrOut) (code fuse.Status) {
	attr, err := fs.RawGetAttr(input.NodeId)
	if err != 0 {
		return err
	}
	out.Attr = *attr
	out.AttrValid = 86400
	return fuse.OK
}

func (fs *OneTreeFileSystem) SetAttr(
	cancel <-chan struct{},
	input *fuse.SetAttrIn,
	out *fuse.AttrOut) (code fuse.Status) {
	attr, err := fs.RawGetAttr(input.NodeId)
	var kvs []onetreefs.KV
	if err != 0 {
		return err
	}
	if size, ok := input.GetSize(); ok {
		// truncate the files as needed
		if size < attr.Size {
			kvs = append(kvs,
				onetreefs.DataTombstones(fs.snap, attr.Ino, size, attr.Size)...)
		}
		if size > 1048576*1048576 { // 1 TiB if a file grows too big
			// then when truncating/deleting we can OOM when
			// generating tombstones. We don't consistently check this
			// (yet) in Write etc and could revisit if we move to
			// extent based tombstones.
			return fuse.Status(syscall.EFBIG)
		}
		if size != attr.Size {
			UpdateMtime(attr)
		}
		attr.Size = size
	}
	if mode, ok := input.GetMode(); ok {
		attr.Mode = (attr.Mode & syscall.S_IFMT) | (mode & 07777)
	}
	if atime, ok := input.GetATime(); ok {
		attr.Atime = uint64(atime.Unix())
		attr.Atimensec = uint32(atime.Nanosecond())
	}
	if mtime, ok := input.GetMTime(); ok {
		attr.Mtime = uint64(mtime.Unix())
		attr.Mtimensec = uint32(mtime.Nanosecond())
	}
	if ctime, ok := input.GetCTime(); ok {
		attr.Ctime = uint64(ctime.Unix())
		attr.Ctimensec = uint32(ctime.Nanosecond())
	} else {
		UpdateCtime(attr)
	}
	if uid, ok := input.GetUID(); ok {
		attr.Owner.Uid = uid
	}
	if gid, ok := input.GetGID(); ok {
		attr.Owner.Gid = gid
	}
	kvs = append(kvs, onetreefs.SerializeAttr(attr))
	errno := fs.snap.Upsert(kvs)
	out.Attr = *attr
	out.AttrValid = 86400
	return fuse.Status(errno)
}

func (fs *OneTreeFileSystem) Mknod(
	cancel <-chan struct{},
	input *fuse.MknodIn,
	name string, out *fuse.EntryOut) (code fuse.Status) {
	if len(name) > 255 {
		return fuse.Status(syscall.ENAMETOOLONG)
	}
	dkv, err := fs.GetDirEnt(input.NodeId, name)
	if err != 0 {
		return err
	}
	if dkv != nil {
		return fuse.EPERM
	}
	attr, err := fs.RawGetAttr(input.NodeId)
	if err != 0 {
		return err
	}
	UpdateCMtime(attr)
	fs.MakeInode(input.Mode, input.Rdev, input.Owner, out)
	return fuse.Status(
		fs.snap.Upsert([]onetreefs.KV{
			MakeDirEnt(input.NodeId, name, out.Attr.Ino, out.Attr.Mode),
			onetreefs.SerializeAttr(attr),
			onetreefs.SerializeAttr(&out.Attr)}))
}

func (fs *OneTreeFileSystem) Mkdir(
	cancel <-chan struct{},
	input *fuse.MkdirIn,
	name string, out *fuse.EntryOut) (code fuse.Status) {
	if len(name) > 255 {
		return fuse.Status(syscall.ENAMETOOLONG)
	}
	dkv, err := fs.GetDirEnt(input.NodeId, name)
	if err != 0 {
		return err
	}
	if dkv != nil {
		return fuse.EPERM
	}
	attr, err := fs.RawGetAttr(input.NodeId)
	if err != 0 {
		return err
	}
	UpdateCMtime(attr)
	attr.Nlink++ // for the new directory's .. entry
	fs.MakeInode(input.Mode|syscall.S_IFDIR, 0, input.Owner, out)
	out.Attr.Nlink++ // for the new directory's . entry
	return fuse.Status(
		fs.snap.Upsert([]onetreefs.KV{
			onetreefs.SerializeAttr(attr),
			MakeDirEnt(input.NodeId, name, out.Attr.Ino, out.Attr.Mode),
			MakeDirEnt(out.Attr.Ino, ".", out.Attr.Ino, syscall.S_IFDIR),
			MakeDirEnt(out.Attr.Ino, "..", input.NodeId, syscall.S_IFDIR),
			onetreefs.SerializeAttr(&out.Attr)}))
}

func (fs *OneTreeFileSystem) Unlink(
	cancel <-chan struct{},
	header *fuse.InHeader,
	name string) (code fuse.Status) {
	dkv, err := fs.GetDirEnt(header.NodeId, name)
	if len(name) > 255 {
		return fuse.Status(syscall.ENAMETOOLONG)
	}
	if err != 0 {
		return err
	}
	dattr, err := fs.RawGetAttr(header.NodeId)
	if err != 0 {
		return err
	}
	UpdateCMtime(dattr)
	attr, err := fs.RawGetAttr(dkv.FileInode)
	if err != 0 {
		return err
	}
	UpdateCMtime(attr)
	attr.Nlink--
	var update []onetreefs.KV
	// TODO we might have reference in memory so may not be able to delete
	if attr.Nlink == 0 {
		// tombstones for the data
		update = append(update,
			onetreefs.DataTombstones(fs.snap, dkv.FileInode, 0, attr.Size)...)
		// create tombstone for the stat
		update = append(update, &onetreefs.AttrKV{Inode: dkv.FileInode, Name: "", Data: nil})
	} else {
		update = append(update, onetreefs.SerializeAttr(attr))
	}
	update = append(update, onetreefs.SerializeAttr(dattr))
	tombstone := *dkv
	tombstone.FileInode = 0
	update = append(update, &tombstone)
	return fuse.Status(fs.snap.Upsert(update))
}

func (fs *OneTreeFileSystem) emptyDir(dirInode uint64) (bool, syscall.Errno) {
	key := &onetreefs.DirKey{Inode: dirInode, Hash: 0, Filename: ""}
	kv, errno := fs.snap.GetNext(key)
	if errno != 0 {
		return false, errno
	}
	for kv != nil {
		if dkv, ok := kv.(*onetreefs.DirKV); ok {
			if dkv.Filename != "." && dkv.Filename != ".." {
				return false, 0
			}
		}
		kv, errno = fs.snap.GetNext(kv.Key())
		if errno != 0 {
			return false, errno
		}
	}
	return true, 0
}

func (fs *OneTreeFileSystem) Rmdir(
	cancel <-chan struct{},
	header *fuse.InHeader,
	name string) (code fuse.Status) {
	if len(name) > 255 {
		return fuse.Status(syscall.ENAMETOOLONG)
	}
	dkv, err := fs.GetDirEnt(header.NodeId, name)
	if err != 0 {
		return err
	}
	dattr, err := fs.RawGetAttr(header.NodeId)
	if err != 0 {
		return err
	}
	UpdateCMtime(dattr)
	dattr.Nlink-- // account for removing child's ".."
	empty, errno := fs.emptyDir(dkv.FileInode)
	if errno != 0 {
		return fuse.Status(errno)
	}
	if !empty {
		return fuse.Status(syscall.ENOTEMPTY)
	}
	update := []onetreefs.KV{
		// tombstone for target's "."
		MakeDirEnt(dkv.FileInode, ".", 0, 0),
		// tombstone for target's ".."
		MakeDirEnt(dkv.FileInode, "..", 0, 0),
		// tombstone for the dir entry
		MakeDirEnt(header.NodeId, name, 0, 0),
		// create tombstone for the stat
		&onetreefs.AttrKV{Inode: dkv.FileInode, Name: "", Data: nil},
		onetreefs.SerializeAttr(dattr)}
	return fuse.Status(fs.snap.Upsert(update))
}

func (fs *OneTreeFileSystem) Rename(
	cancel <-chan struct{},
	input *fuse.RenameIn,
	oldName string,
	newName string) (code fuse.Status) {
	if len(oldName) > 255 {
		return fuse.Status(syscall.ENAMETOOLONG)
	}
	if len(newName) > 255 {
		return fuse.Status(syscall.ENAMETOOLONG)
	}
	source, err := fs.GetDirEnt(input.NodeId, oldName)
	if err != 0 {
		return err
	}
	target, err := fs.GetDirEnt(input.Newdir, newName)
	if err != 0 {
		return err
	}
	srcAttr, err := fs.RawGetAttr(source.FileInode)
	if err != 0 {
		return err
	}
	oldAttr, err := fs.RawGetAttr(input.NodeId)
	if err != 0 {
		return err
	}
	newAttr, err := fs.RawGetAttr(input.Newdir)
	if err != 0 {
		return err
	}
	var update []onetreefs.KV
	if target != nil {
		if target.Mode == syscall.DT_DIR {
			empty, errno := fs.emptyDir(target.FileInode)
			if errno != 0 {
				return fuse.Status(errno)
			}
			if !empty {
				return fuse.Status(syscall.ENOTEMPTY)
			}
			update = append(update,
				// tombstone for target's "."
				MakeDirEnt(target.FileInode, ".", 0, 0),
				// tombstone for target's ".."
				MakeDirEnt(target.FileInode, "..", 0, 0),
				&onetreefs.AttrKV{Inode: target.FileInode, Name: "", Data: nil})
			newAttr.Nlink-- // for ".."
		} else {
			targetAttr, err := fs.RawGetAttr(target.FileInode)
			if err != 0 {
				return err
			}
			targetAttr.Nlink--
			if targetAttr.Nlink == 0 {
				// remove the target inode
				update = append(update,
					onetreefs.DataTombstones(fs.snap, target.FileInode, 0, targetAttr.Size)...)
				update = append(update, &onetreefs.AttrKV{Inode: target.FileInode, Name: "", Data: nil})
			} else {
				UpdateCtime(targetAttr)
				update = append(update, onetreefs.SerializeAttr(targetAttr))
			}
		}
	}
	if source.Mode == syscall.DT_DIR {
		// to account for moving ".." across
		oldAttr.Nlink--
		newAttr.Nlink++
	}
	UpdateCtime(srcAttr)
	UpdateCMtime(oldAttr)
	UpdateCMtime(newAttr)
	update = append(update,
		// tombstone in old directory
		MakeDirEnt(input.NodeId, oldName, 0, 0),
		// entry in new directory
		MakeDirEnt(input.Newdir, newName, source.FileInode, uint32(source.Mode)<<12),
		onetreefs.SerializeAttr(srcAttr),
		onetreefs.SerializeAttr(oldAttr),
		onetreefs.SerializeAttr(newAttr),
	)
	return fuse.Status(fs.snap.Upsert(update))
}

func (fs *OneTreeFileSystem) Link(
	cancel <-chan struct{},
	input *fuse.LinkIn,
	name string, out *fuse.EntryOut) (code fuse.Status) {
	dkv, err := fs.GetDirEnt(input.NodeId, name)
	if len(name) > 255 {
		return fuse.Status(syscall.ENAMETOOLONG)
	}
	if err != 0 {
		return err
	}
	if dkv != nil {
		return fuse.EPERM
	}
	dAttr, err := fs.RawGetAttr(input.NodeId)
	if err != 0 {
		return err
	}
	UpdateCMtime(dAttr)
	attr, err := fs.RawGetAttr(input.Oldnodeid)
	if err != 0 {
		return err
	}
	UpdateCtime(attr)
	attr.Nlink++
	out.Attr = *attr
	out.NodeId = input.Oldnodeid
	out.AttrValid = 86400
	out.EntryValid = 86400
	return fuse.Status(
		fs.snap.Upsert([]onetreefs.KV{
			MakeDirEnt(input.NodeId, name, out.Attr.Ino, out.Attr.Mode),
			onetreefs.SerializeAttr(&out.Attr),
			onetreefs.SerializeAttr(dAttr)}))
}

func (fs *OneTreeFileSystem) Symlink(
	cancel <-chan struct{},
	header *fuse.InHeader,
	pointedTo string,
	linkName string,
	out *fuse.EntryOut) (code fuse.Status) {
	dkv, err := fs.GetDirEnt(header.NodeId, linkName)
	if len(linkName) > 255 {
		return fuse.Status(syscall.ENAMETOOLONG)
	}
	if err != 0 {
		return err
	}
	if dkv != nil {
		return fuse.EPERM
	}
	dattr, err := fs.RawGetAttr(header.NodeId)
	if err != 0 {
		return err
	}
	UpdateCMtime(dattr)
	fs.MakeInode(syscall.S_IFLNK|0777, 0, header.Owner, out)
	out.Attr.Size = uint64(len(pointedTo))
	return fuse.Status(
		fs.snap.Upsert([]onetreefs.KV{
			MakeDirEnt(header.NodeId, linkName, out.Attr.Ino, out.Attr.Mode),
			onetreefs.SerializeAttr(&out.Attr),
			onetreefs.SerializeAttr(dattr),
			&onetreefs.DataKV{Inode: out.Attr.Ino, Start: 0, End: out.Attr.Size, Data: []byte(pointedTo)}}))
}

func (fs *OneTreeFileSystem) Readlink(
	cancel <-chan struct{},
	header *fuse.InHeader) (out []byte, code fuse.Status) {
	attr, err := fs.RawGetAttr(header.NodeId)
	if err != 0 {
		return nil, err
	}
	contents := make([]byte, attr.Size)
	out, errno := fs.snap.GetData(header.NodeId, 0, contents)
	return out, fuse.Status(errno)
}

// Access
// misc Xattr stuff

func (fs *OneTreeFileSystem) Create(
	cancel <-chan struct{},
	input *fuse.CreateIn,
	name string,
	out *fuse.CreateOut) (code fuse.Status) {
	if len(name) > 255 {
		return fuse.Status(syscall.ENAMETOOLONG)
	}
	dkv, err := fs.GetDirEnt(input.NodeId, name)
	if err != 0 {
		return err
	}
	if dkv != nil {
		return fuse.EPERM
	}
	dattr, err := fs.RawGetAttr(input.NodeId)
	if err != 0 {
		return err
	}
	UpdateCMtime(dattr)
	fs.MakeInode(input.Mode, 0, input.Owner, &out.EntryOut)
	return fuse.Status(
		fs.snap.Upsert([]onetreefs.KV{
			MakeDirEnt(input.NodeId, name, out.Attr.Ino, out.Attr.Mode),
			onetreefs.SerializeAttr(&out.Attr),
			onetreefs.SerializeAttr(dattr)}))
}

func (fs *OneTreeFileSystem) Tmpfile(
	cancel <-chan struct{},
	input *fuse.CreateIn, out *fuse.CreateOut) (code fuse.Status) {
	fs.MakeInode(input.Mode, 0, input.Owner, &out.EntryOut)
	return fuse.Status(fs.snap.Upsert([]onetreefs.KV{onetreefs.SerializeAttr(&out.Attr)}))
	// TODO maybe not complete
}

func (fs *OneTreeFileSystem) Open(
	cancel <-chan struct{},
	input *fuse.OpenIn, out *fuse.OpenOut) (status fuse.Status) {
	// for now a no-op
	return fuse.OK
}

func (fs *OneTreeFileSystem) Read(
	cancel <-chan struct{},
	input *fuse.ReadIn, buf []byte) (fuse.ReadResult, fuse.Status) {
	data, errno := fs.snap.GetData(input.NodeId, uint64(input.Offset), buf)
	return fuse.ReadResultData(data), fuse.Status(errno)
}

func (fs *OneTreeFileSystem) Write(
	cancel <-chan struct{},
	input *fuse.WriteIn, data []byte) (written uint32, code fuse.Status) {
	attr, err := fs.RawGetAttr(input.NodeId)
	if err != 0 {
		return 0, err
	}
	kvs := onetreefs.BytesToKVs(fs.snap, input.NodeId, uint64(input.Offset), data)
	if attr.Size < uint64(input.Offset)+uint64(input.Size) {
		attr.Size = uint64(input.Offset) + uint64(input.Size)
	}
	UpdateMtime(attr)
	kvs = append(kvs, onetreefs.SerializeAttr(attr))
	errno := fs.snap.Upsert(kvs)
	return uint32(len(data)), fuse.Status(errno)
}

func (fs *OneTreeFileSystem) OpenDir(
	cancel <-chan struct{},
	input *fuse.OpenIn,
	out *fuse.OpenOut) (status fuse.Status) {
	fs.lock.Lock()
	defer fs.lock.Unlock()
	fh := fs.nextFh
	fs.nextFh++
	fs.dirHandles[fh] = nil
	out.Fh = fh
	return fuse.OK
}

func (fs *OneTreeFileSystem) ReadDir(
	cancel <-chan struct{},
	input *fuse.ReadIn,
	out *fuse.DirEntryList) fuse.Status {
	fs.lock.Lock()
	handleKV := fs.dirHandles[input.Fh]
	fs.lock.Unlock()
	var key onetreefs.Key
	if input.Offset == 0 {
		// (re-)start; nil handleKV is allowed
		key = &onetreefs.DirKey{Inode: input.NodeId, Hash: input.Offset, Filename: ""}
	} else if handleKV == nil {
		// no longer open
		return fuse.OK
	} else if input.Offset != handleKV.Hash {
		// seek
		key = &onetreefs.DirKey{Inode: input.NodeId, Hash: input.Offset, Filename: ""}
	} else {
		key = handleKV.Key()
	}

	kv, errno := fs.snap.GetNext(key)
	if errno != 0 {
		return fuse.Status(errno)
	}
	for kv != nil {
		if dkv, ok := kv.(*onetreefs.DirKV); ok {
			if !out.AddDirEntry(fuse.DirEntry{
				Mode: uint32(dkv.Mode) << 12,
				Name: dkv.Filename,
				Ino:  dkv.FileInode,
				Off:  dkv.Hash}) {
				// the DirEntryList is full
				return fuse.OK
			}
			fs.lock.Lock()
			fs.dirHandles[input.Fh] = dkv
			fs.lock.Unlock()
		} else {
			// we've read all the directory entries
			return fuse.OK
		}
		kv, errno = fs.snap.GetNext(kv.Key())
		if errno != 0 {
			return fuse.Status(errno)
		}
	}
	return fuse.OK
}

func (fs *OneTreeFileSystem) ReleaseDir(input *fuse.ReleaseIn) {
	fs.lock.Lock()
	defer fs.lock.Unlock()
	delete(fs.dirHandles, input.Fh)
}

// ReadDirPlus

func (fs *OneTreeFileSystem) StatFs(
	cancel <-chan struct{},
	input *fuse.InHeader, out *fuse.StatfsOut) (code fuse.Status) {
	sb := fs.snap.Superblock()
	blocks := sb.FsSize - uint64(sb.RootlogRes/sb.BlockSize)
	// everywhere statfs says blocks we mean internal pages
	block2page := uint64(sb.BlockSize / sb.PageSize)
	out.Blocks = blocks * block2page              // total blocks
	out.Bfree = fs.snap.FreeBlocks() * block2page // free blocks
	// TODO save a margin for root
	out.Bavail = out.Bfree   // free for a non-superuser
	out.Files = 0            // total number of inodes
	out.Ffree = 0            // free inodes
	out.Bsize = sb.PageSize  // block size
	out.NameLen = 255        // maximum filename length
	out.Frsize = sb.PageSize // fragment size
	return fuse.OK
}

func (fs *OneTreeFileSystem) GetDirEnt(parentInode uint64, name string) (*onetreefs.DirKV, fuse.Status) {
	kv, errno := fs.snap.Get(&onetreefs.DirKey{Inode: parentInode, Hash: onetreefs.HashFilename(name), Filename: name})
	if errno != 0 {
		return nil, fuse.Status(errno)
	}
	if kv == nil {
		return nil, fuse.OK
	}
	return kv.(*onetreefs.DirKV), fuse.OK
}

func MakeDirEnt(parentInode uint64, name string, fileInode uint64, mode uint32) *onetreefs.DirKV {
	return &onetreefs.DirKV{
		Inode:     parentInode,
		Hash:      onetreefs.HashFilename(name),
		Filename:  name,
		FileInode: fileInode,
		Mode:      byte(mode >> 12)}
}

func (fs *OneTreeFileSystem) RawGetAttr(ino uint64) (*fuse.Attr, fuse.Status) {
	kv, errno := fs.snap.Get(&onetreefs.AttrKey{Inode: ino, Name: ""})
	if kv == nil {
		return nil, fuse.ENOENT
	}
	if errno != 0 {
		return nil, fuse.Status(errno)
	}
	return onetreefs.DeserializeAttr(kv), fuse.OK
}

func (fs *OneTreeFileSystem) MakeInode(
	mode uint32,
	rdev uint32,
	owner fuse.Owner,
	out *fuse.EntryOut) {
	out.NodeId = fs.snap.AllocInode()
	out.Attr.Ino = out.NodeId
	out.Attr.Mode = mode
	out.Attr.Nlink = 1
	out.Attr.Owner = owner
	out.Attr.Rdev = rdev
	out.Attr.Size = 0
	now := time.Now()
	out.Attr.SetTimes(&now, &now, &now)
	out.EntryValid = 86400 // a day
	out.AttrValid = 86400
}

func UpdateCtime(attr *fuse.Attr) {
	now := time.Now()
	attr.Ctime = uint64(now.Unix())
	attr.Ctimensec = uint32(now.Nanosecond())
}

func UpdateMtime(attr *fuse.Attr) {
	now := time.Now()
	attr.Mtime = uint64(now.Unix())
	attr.Mtimensec = uint32(now.Nanosecond())
}

func UpdateCMtime(attr *fuse.Attr) {
	now := time.Now()
	attr.Ctime = uint64(now.Unix())
	attr.Ctimensec = uint32(now.Nanosecond())
	attr.Mtime = uint64(now.Unix())
	attr.Mtimensec = uint32(now.Nanosecond())
}
