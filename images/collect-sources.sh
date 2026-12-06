#!/usr/bin/env bash
set -euo pipefail
export PATH="$PATH:/usr/lib/apt"
# Perl is part of the installed dpkg toolchain. Do not refresh apt indexes here.
exec perl - "$@" <<'PERL'
use strict;
use warnings;
use Digest::SHA qw(sha256_hex);
use File::Temp qw(tempdir);
use File::Path qw(make_path);
use File::Copy qw(copy);
use File::Basename qw(dirname);
use Cwd qw(abs_path getcwd);
END { chdir '/'; }

my ($manifest, $vendors, $out) = @ARGV;
die "usage: collect-sources.sh PACKAGES VENDORS NEW_DIR\n" unless @ARGV == 3;
die "output exists: $out\n" if -e $out || -l $out;
$manifest = abs_path($manifest);
$vendors = abs_path($vendors);
my $launchpad_ledger = dirname($vendors) . '/launchpad-sources.tsv';
my $cwd = getcwd();
$out = "$cwd/$out" unless $out =~ m{^/};
my $tmp = tempdir("$out.tmp.XXXXXX", CLEANUP => 1);
make_path("$tmp/ubuntu", "$tmp/docker");

sub read_file {
    my ($path) = @_;
    open my $fh, '<', $path or die "$path: $!\n";
    local $/;
    return <$fh>;
}
sub run {
    system(@_) == 0 or die "command failed: @_\n";
}
sub digest {
    my ($path) = @_;
    open my $fh, '<', $path or die "$path: $!\n";
    return Digest::SHA->new(256)->addfile($fh)->hexdigest;
}
sub capture {
    open my $fh, '-|', @_ or die "execute @_: $!\n";
    local $/;
    my $text = <$fh>;
    close $fh or die "command failed: @_\n";
    return $text;
}
sub store {
    my ($from, $to) = @_;
    if (-e $to) {
        die "source filename collision: $to\n" unless digest($from) eq digest($to);
        return;
    }
    copy($from, $to) or die "copy $from: $!\n";
}
sub source_checksums {
    my ($metadata) = @_;
    die "missing SHA-256 metadata\n" unless
        $metadata =~ /^Checksums-Sha256:\n((?:[ \t]+[^\n]+\n?)+)/m;
    my %files;
    for my $line (split /\n/, $1) {
        die "invalid source checksum: $line\n" unless
            $line =~ /^\s+([a-f0-9]{64})\s+([0-9]+)\s+([A-Za-z0-9][A-Za-z0-9.+:~_\-]*)$/;
        my ($sha, $size, $file) = ($1, $2, $3);
        die "conflicting source metadata: $file\n" if exists $files{$file} && $files{$file} ne "$sha $size";
        $files{$file} = "$sha $size";
    }
    return \%files;
}
sub url_segment {
    my ($value) = @_;
    $value =~ s/([^A-Za-z0-9._~-])/sprintf("%%%02X", ord($1))/ge;
    return $value;
}
sub launchpad_source {
    my ($name, $version, $dsc_sha) = @_;
    my $base = "https://launchpad.net/ubuntu/+archive/primary/+sourcefiles/$name/" . url_segment($version) . '/';
    (my $file_version = $version) =~ s/^[0-9]+://;
    my $dsc = "${name}_${file_version}.dsc";
    run('apt-helper', 'download-file', $base . url_segment($dsc), $dsc, "SHA256:$dsc_sha");
    die "Launchpad descriptor digest mismatch: $name=$version\n" unless digest($dsc) eq $dsc_sha;
    my $metadata = read_file($dsc);
    $metadata =~ s/\r\n/\n/g;
    die "Launchpad source identity mismatch: $name=$version\n" unless
        $metadata =~ /^Source: \Q$name\E$/m && $metadata =~ /^Version: \Q$version\E$/m;
    my $files = source_checksums($metadata);
    die "invalid Launchpad source inventory\n" unless keys(%$files) && !exists $files->{$dsc};
    for my $file (sort keys %$files) {
        my ($sha) = split / /, $files->{$file};
        run('apt-helper', 'download-file', $base . url_segment($file), $file, "SHA256:$sha");
    }
    $files->{$dsc} = $dsc_sha . ' ' . (-s $dsc);
    return $files;
}
my %launchpad;
my @launchpad_rows = split /\n/, read_file($launchpad_ledger);
die "invalid Launchpad header\n" unless shift(@launchpad_rows) eq "source\tversion\tdsc_sha256";
for (@launchpad_rows) {
    next if /^#/ || /^\s*$/;
    die "invalid Launchpad row\n" unless
        /^([a-z0-9][a-z0-9+.-]*)\t([A-Za-z0-9.+:~\-]+)\t([a-f0-9]{64})$/;
    my ($pair, $sha) = ("$1=$2", $3);
    die "duplicate Launchpad source: $pair\n" if exists $launchpad{$pair};
    $launchpad{$pair} = $sha;
}
my $used_launchpad = 0;
my %vendor;
my @ledger = split /\n/, read_file($vendors);
die "invalid vendor header\n" unless shift(@ledger) eq
    "package\tversion\tcomponent\trevision\tlicense\turl\tsha256\tnotice";
for (@ledger) {
    next if /^#/ || /^\s*$/;
    my @row = split /\t/, $_, -1;
    die "invalid vendor row\n" unless @row == 8 && !grep { $_ eq '' } @row;
    push @{$vendor{"$row[0]=$row[1]"}}, \@row;
}
my (%pairs, %primary, %selected);
my @packages = split /\n/, read_file($manifest);
die "invalid package header\n" unless shift(@packages) eq
    "binary\tversion\tarch\tsource\tsource_version\tbuilt_using\torigin";
die "empty package manifest\n" unless @packages;
for (@packages) {
    my @p = split /\t/, $_, -1;
    die "invalid package row\n" unless @p == 7;
    die "invalid origin\n" unless $p[6] eq 'ubuntu' || $p[6] eq 'docker';
    if ($p[6] eq 'ubuntu') {
        $pairs{"$p[3]=$p[4]"} = 1;
        $primary{"$p[3]=$p[4]"} = 1;
    }
    $selected{"$p[0]=$p[1]"} = 1 if $p[6] eq 'docker';
    for my $dep (split /,\s*/, $p[5]) {
        die "invalid Built-Using: $dep\n" unless $dep =~ /^([a-z0-9][a-z0-9+.-]*) \(= ([^\s()]+)\)$/;
        $pairs{"$1=$2"} = 1;
    }
}
# P5-T3-B1 accepts reviewed upstream tags/commits as corresponding vendor sources.
my %components = (
    'docker-ce' => [qw(moby)],
    'docker-ce-cli' => [qw(cli)],
    'containerd.io' => [qw(containerd runc)],
    'docker-buildx-plugin' => [qw(buildx)],
);
for my $package (sort keys %selected) {
    die "unreviewed Docker package: $package\n" unless $vendor{$package};
    my ($name) = split /=/, $package, 2;
    die "unknown Docker package: $name\n" unless $components{$name};
    my %found = map { $_->[2] => 1 } @{$vendor{$package}};
    for (@{$components{$name}}) {
        die "unreviewed Docker component: $package $_\n" unless $found{$_};
    }
}
my @origins = ("source\tversion\torigin\n");
for my $pair (sort keys %pairs) {
    die "invalid source identity: $pair\n" unless $pair =~ /^([a-z0-9][a-z0-9+.-]*)=([A-Za-z0-9.+:~\-]+)$/;
    my ($name, $version) = ($1, $2);
    my $metadata = capture('apt-cache', 'showsrc', '--only-source', $name);
    my %files;
    my $found = 0;
    for my $stanza (split /\n\n+/, $metadata) {
        next unless $stanza =~ /^Package: \Q$name\E$/m && $stanza =~ /^Version: \Q$version\E$/m;
        $found = 1;
        my $checksums = source_checksums($stanza);
        for my $file (keys %$checksums) {
            die "conflicting source metadata: $file\n" if
                exists $files{$file} && $files{$file} ne $checksums->{$file};
            $files{$file} = $checksums->{$file};
        }
    }
    my $download = tempdir("$tmp/download.XXXXXX", CLEANUP => 1);
    chdir $download or die "$download: $!\n";
    my $origin = 'ubuntu';
    if ($found) {
        die "incomplete authenticated source metadata: $pair\n" unless
            keys(%files) >= 2 && grep { /\.dsc$/ } keys %files;
        run('apt-get', '-o', 'APT::Get::AllowUnauthenticated=false',
            '-o', 'Acquire::AllowInsecureRepositories=false',
            '-o', 'Acquire::AllowDowngradeToInsecureRepositories=false',
            'source', '--download-only', '--only-source', $pair);
    } else {
        die "exact primary source unavailable: $pair\n" if $primary{$pair};
        die "Launchpad source requires explicit approval in images/launchpad-sources.tsv: $pair\n"
            unless exists $launchpad{$pair};
        $origin = 'launchpad';
        %files = %{launchpad_source($name, $version, $launchpad{$pair})};
        $used_launchpad = 1;
    }
    for my $file (sort keys %files) {
        my ($sha, $size) = split / /, $files{$file};
        die "incomplete source: $pair $file\n" unless -f $file && !-l $file && -s $file == $size;
        die "source digest mismatch: $file\n" unless digest($file) eq $sha;
        store($file, "$tmp/ubuntu/$file");
    }
    push @origins, "$name\t$version\t$origin\n";
    chdir $cwd or die "$cwd: $!\n";
    File::Path::remove_tree($download);
}
for my $package (sort keys %selected) {
    for my $r (@{$vendor{$package}}) {
        my (undef, undef, $component, $revision, undef, $url, $sha, $notice) = @$r;
        die "invalid vendor artifact\n" unless $url =~ m{^https://} && $sha =~ /^[a-f0-9]{64}$/ &&
            "$component-$revision" =~ /^[A-Za-z0-9.+_\-]+$/;
        die "invalid vendor notice path: $notice\n" unless $notice =~ m{^vendor-notices/[a-z0-9-]+\.txt$};
        $notice = dirname($vendors) . "/$notice";
        die "missing vendor notice: $notice\n" unless -f $notice && !-l $notice;
        my $file = "$tmp/vendor-download";
        run('apt-helper', 'download-file', $url, $file, "SHA256:$sha");
        die "vendor digest mismatch: $url\n" unless digest($file) eq $sha;
        store($file, "$tmp/docker/$component-$revision.source");
        store($notice, "$tmp/docker/$component-$revision.NOTICE");
        unlink $file or die "$file: $!\n";
    }
}
store($vendors, "$tmp/docker/vendor-sources.tsv") if keys %selected;
store($launchpad_ledger, "$tmp/ubuntu/launchpad-sources.tsv") if $used_launchpad;
open my $origins, '>', "$tmp/origins.tsv" or die "$!\n";
print $origins @origins;
close $origins or die "$!\n";
open my $receipt, '>', "$tmp/packages.sha256" or die "$!\n";
print $receipt sha256_hex(read_file($manifest)), "  packages.tsv\n";
close $receipt or die "$!\n";
chdir $tmp or die "$!\n";
run('bash', '-c', 'find ubuntu docker origins.tsv -type f -print0 | sort -z | xargs -0 -r sha256sum >SHA256SUMS');
chdir $cwd or die "$!\n";
rename $tmp, $out or die "publish sources: $!\n";
PERL
