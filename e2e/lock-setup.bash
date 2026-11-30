# shellcheck shell=bash
# Both test tasks populate the same host cache. Hold this descriptor only during setup.
setup_cache="${XDG_CACHE_HOME:-$HOME/.cache}/sbxr"
mkdir -p "$setup_cache"
exec 7>>"$setup_cache/test-setup.lock"
perl -MFcntl=:flock -e 'open(my $lock, ">&=", 7) or die $!; flock($lock, LOCK_EX) or die $!'
