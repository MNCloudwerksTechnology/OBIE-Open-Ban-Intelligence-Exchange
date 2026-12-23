// Package docker holds the test that blocks attackers in front of real
// Docker containers (ADR 0037). It runs a Docker daemon of its own in a
// privileged container, so it needs Docker and the docker build tag:
// make docker-check.
package docker
