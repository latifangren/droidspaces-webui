SKIPUNZIP=0

ui_print "****************************************"
ui_print " Droidspaces All-in-One Engine & WebUI "
ui_print " 100% Standalone Headless Container Host"
ui_print "****************************************"

DROIDSPACES_DIR="/data/local/Droidspaces"
mkdir -p "$DROIDSPACES_DIR/bin" || abort "! Cannot create $DROIDSPACES_DIR/bin"
mkdir -p "$DROIDSPACES_DIR/Logs"
mkdir -p "$DROIDSPACES_DIR/Containers"
mkdir -p "$DROIDSPACES_DIR/rootfs"

# Every copy is checked: a module that installs "successfully" with a
# missing binary or helper script only fails later, at first use, with
# no hint that the install was incomplete.
install_file() {
    src="$1"
    dst="$2"
    if [ ! -f "$src" ]; then
        abort "! Missing bundled file: $src"
    fi
    cp -f "$src" "$dst" || abort "! Failed to copy $src to $dst"
    chmod 755 "$dst" || abort "! Failed to chmod $dst"
}

# Install native core C binaries directly to /data/local/Droidspaces/bin/
install_file "$MODPATH/bin/droidspaces" "$DROIDSPACES_DIR/bin/droidspaces"
install_file "$MODPATH/bin/busybox" "$DROIDSPACES_DIR/bin/busybox"

# Install helper scripts into /data/local/Droidspaces/bin/
for script in post_extract_fixes.sh sparsemgr.sh export_container.sh rootfs_jail.sh validate_rootfs.sh convert_rootfs.sh; do
    install_file "$MODPATH/$script" "$DROIDSPACES_DIR/bin/$script"
done
install_file "$MODPATH/bin/chkrunit.sh" "$DROIDSPACES_DIR/bin/chkrunit.sh"

# Enable daemon mode flag so core daemon starts on boot
echo "1" > "$DROIDSPACES_DIR/.daemon_mode"

# Permissions
set_perm_recursive "$MODPATH" 0 0 0755 0644
set_perm "$MODPATH/service.sh" 0 0 0755
set_perm "$MODPATH/post-fs-data.sh" 0 0 0755
[ -f "$MODPATH/bin/droidspaces" ] && set_perm "$MODPATH/bin/droidspaces" 0 0 0755
[ -f "$MODPATH/bin/busybox" ] && set_perm "$MODPATH/bin/busybox" 0 0 0755
[ -f "$MODPATH/bin/dsweb_arm64" ] && set_perm "$MODPATH/bin/dsweb_arm64" 0 0 0755
[ -f "$MODPATH/post_extract_fixes.sh" ] && set_perm "$MODPATH/post_extract_fixes.sh" 0 0 0755
[ -f "$MODPATH/sparsemgr.sh" ] && set_perm "$MODPATH/sparsemgr.sh" 0 0 0755
[ -f "$MODPATH/export_container.sh" ] && set_perm "$MODPATH/export_container.sh" 0 0 0755
[ -f "$MODPATH/rootfs_jail.sh" ] && set_perm "$MODPATH/rootfs_jail.sh" 0 0 0755
[ -f "$MODPATH/validate_rootfs.sh" ] && set_perm "$MODPATH/validate_rootfs.sh" 0 0 0755
[ -f "$MODPATH/convert_rootfs.sh" ] && set_perm "$MODPATH/convert_rootfs.sh" 0 0 0755
[ -f "$MODPATH/droidspaces_autoboot.sh" ] && set_perm "$MODPATH/droidspaces_autoboot.sh" 0 0 0755
[ -f "$MODPATH/bin/chkrunit.sh" ] && set_perm "$MODPATH/bin/chkrunit.sh" 0 0 0755

ui_print "- Core C Engine installed."
ui_print "- Svelte 5 WebUI Dashboard installed."
ui_print "- Access after boot at http://<phone-ip>:84"
