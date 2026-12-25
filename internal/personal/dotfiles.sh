# Installs the dotfiles of the personal setup, as the agent user.
# Arguments: the folder of the dotfiles, or the home folder when there are
# none, then the install command or "".
set -eu
dir=$1
cd "$dir"
if [ -n "$2" ]; then
	exec /bin/sh -c "$2"
fi
for f in install.sh install bootstrap.sh bootstrap script/bootstrap setup.sh setup script/setup; do
	[ -f "$f" ] || continue
	if [ -x "$f" ]; then
		exec "./$f"
	elif command -v bash >/dev/null 2>&1; then
		exec bash "./$f"
	fi
	exec /bin/sh "./$f"
done
# No install script: a link in the home folder for each dotfile. When both
# places have a folder with the same name, the links go into that folder.
link() {
	if [ -d "$1" ] && [ -d "$2" ] && [ ! -L "$2" ]; then
		for f in "$1"/* "$1"/.[!.]*; do
			if [ -e "$f" ] || [ -L "$f" ]; then
				(link "$f" "$2/${f##*/}")
			fi
		done
		return
	fi
	ln -sfn "$1" "$2"
}
for f in .[!.]*; do
	case $f in
	.git | .gitignore | .gitattributes | .gitmodules | .github | .gitlab-ci.yml | .editorconfig | .DS_Store) continue ;;
	esac
	if [ -e "$f" ] || [ -L "$f" ]; then
		(link "$dir/$f" "$HOME/$f")
	fi
done
