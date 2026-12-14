// Package hostbinaries holds the tests of release.yml's host binaries, which only a pushed tag runs: who may sign and
// who may write, the runner each platform's binary is checked on, and the path of the files from the job that builds
// them (hack/release/binaries.sh) through the signature of their checksums, its verification and each binary's
// version, to the GitHub Release. The tests run those jobs' steps with bash, in order, with fakes of cosign and gh and
// a stand-in for the broker's binary, and pass the files between jobs as the artifact actions would. They hold
// host-binaries.yml, which tries the same build, check and runner labels on a pull request, to release.yml's labels
// and run its jobs too.
package hostbinaries
