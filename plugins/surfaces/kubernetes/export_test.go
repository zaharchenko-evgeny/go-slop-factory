package kubernetes

import "github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"

// SetDocker replaces the docker CLI that builds and pushes the tool images.
func (s *Surface) SetDocker(run common.DockerRunner) { s.docker = run }
