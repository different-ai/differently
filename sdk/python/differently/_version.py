"""The version, in both its forms. The build runs this file by itself, so it
imports nothing from the package."""

#: The Differently release this SDK belongs to, spelled as its tag is.
#: scripts/release-prep.sh sets it.
RELEASE = "0.1.0-rc.12"

#: The same release as PyPI spells it: 1.2.3-rc.4 is 1.2.3rc4 there.
__version__ = RELEASE.replace("-rc.", "rc")
