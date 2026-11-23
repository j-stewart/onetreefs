#!/bin/bash

set -e

ORIG=`pwd`
go build -o /tmp/format ./cmd/format
go build -o /tmp/fs ./cmd/fs
/tmp/format /tmp/disk.img
mkdir -p /mnt/test
/tmp/fs /tmp/disk.img /mnt/test >/var/log/onetreefs.log 2>&1 &
cd /mnt/test
prove -rf /opt/pjdfstest/tests/
cd $ORIG
fusermount -u /mnt/test
