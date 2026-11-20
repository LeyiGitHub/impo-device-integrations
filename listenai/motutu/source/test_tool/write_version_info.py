"""Stamp the Windows executable with the same version displayed by the UI."""
import sys
from pathlib import Path
from test_tool.production_store import TOOL_VERSION


def write_version_info(target, name):
    version = tuple(int(part) for part in TOOL_VERSION.split('.')) + (0,)
    strings = {
        'CompanyName': 'LifelikeCore', 'FileDescription': 'LifelikeCore Mass Production Tool',
        'FileVersion': TOOL_VERSION, 'ProductVersion': TOOL_VERSION,
        'ProductName': 'LifelikeCore Mass Production Tool', 'OriginalFilename': name + '.exe',
    }
    values = ',\n'.join(f'StringStruct({key!r}, {value!r})' for key, value in strings.items())
    Path(target).write_text(
        f'VSVersionInfo(ffi=FixedFileInfo(filevers={version!r}, prodvers={version!r}, '
        'mask=0x3f, flags=0, OS=0x40004, fileType=1, subtype=0, date=(0, 0)), '
        f'kids=[StringFileInfo([StringTable("040904B0", [{values}])]), '
        'VarFileInfo([VarStruct("Translation", [1033, 1200])])])', encoding='utf-8')


if __name__ == '__main__':
    write_version_info(sys.argv[1], sys.argv[2])
