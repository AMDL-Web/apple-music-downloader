#!/usr/bin/env bash
set -eu
goversion=$1 hash=$2 day=$3 save=$5
family="go-build-v2-$RUNNER_OS-$RUNNER_ARCH-$goversion-$BUILD_FAMILY-"
generation=$family
case "$BUILD_FAMILY" in
  # Rotate writer generations daily so high-velocity main merges never snowball
  # multi-day GOCACHE objects (Go only trims objects untouched for 5 days) into
  # multi-GB tarballs. PR readers (save=false) still fall back to previous days
  # via $family while waiting for the first daily main writer.
  plain|cover|race|race-ui|dist|lint) generation="$family$day-" ;;
esac
scope="$generation$BUILD_SCOPE-"

echo "build_key=$scope$hash-$day"
echo 'build_restore_keys<<END'
echo "$scope$hash-"
echo "$scope"
echo "$generation"
if [[ "$save" == false && "$generation" != "$family" ]]; then
  echo "$family"
fi
echo 'END'
