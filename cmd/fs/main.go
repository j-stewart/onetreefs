package main

import (
	"log"
	"os"

	"github.com/hanwen/go-fuse/v2/fuse"
	"setbang.org/onetreefs"
)

func main() {
	diskFile := os.Args[1]
	mountPoint := os.Args[2]
	dev, err := onetreefs.OpenFileDevice(diskFile)
	if err != nil {
		log.Fatalf("error opening disk file: %v\n", err)
	}
	super, err := onetreefs.ReadSuperRoot(dev)
	if err != nil {
		log.Fatalf("error reading superblock: %v\n", err)
	}
	snap := super.GetSnapshotByName("")
	if snap == nil {
		log.Fatalf("No default snapshot found\n")
	}
	server, err := fuse.NewServer(
		&OneTreeFileSystem{
			RawFileSystem: fuse.NewDefaultRawFileSystem(),
			nextFh:        1,
			dirHandles:    make(map[uint64]*onetreefs.DirKV),
			snap:          snap},
		mountPoint,
		&fuse.MountOptions{
			FsName: diskFile,
			Name: "onetreefs",
			Debug:              true,
			DisableReadDirPlus: true,
			AllowOther:         true,
			Options:            []string{"default_permissions"},
		})
	if err != nil {
		log.Fatalf("error starting fuse server: %v\n", err)
	}
	server.Serve()
}
