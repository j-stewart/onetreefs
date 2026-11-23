# Run pjdfstest on onetreefs in a docker container

First build the container (from this directory):

```
docker build -t onetreefs-pjdfstest .
```

Then run the container:

```
docker run --rm -it \
  --device /dev/fuse \
  --cap-add SYS_ADMIN \
  -v "$PWD/..":/onetreefs \
  -v go-mod-cache:/go/pkg/mod \
  -v go-build-cache:/root/.cache/go-build \
onetreefs-pjdfstest bash
```

Inside the container, run the tests:

```
bash docker-pjdfstest/run.sh
```

The FUSE process logs can be found in `/var/log/onetreefs.log`
