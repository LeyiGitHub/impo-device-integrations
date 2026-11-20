# -*- mode: python ; coding: utf-8 -*-


a = Analysis(
    ['test_tool/mass_production_tool.py'],
    pathex=[],
    binaries=[],
    datas=[(f'tools/{name}.py', 'tools') for name in ('v2_test_bench', 'tdoa_direction_dashboard', 'nfc_board_pair_test', 'nfc_peer_dashboard', 'nfc_speed_test', 'quadruped_motion_studio')] + [('tools/quadruped_studio_assets', 'tools/quadruped_studio_assets'), ('tools/adb', 'tools/adb'), ('tools/cskburn', 'tools/cskburn')],
    hiddenimports=['test_tool.mass_tool_support', 'test_tool.peripheral_suite', 'test_tool.packaged_selftest', 'statistics'],
    hookspath=[],
    hooksconfig={},
    runtime_hooks=[],
    excludes=[],
    noarchive=False,
    optimize=0,
)
pyz = PYZ(a.pure)

exe = EXE(
    pyz,
    a.scripts,
    [],
    exclude_binaries=True,
    name='LifelikeCoreMassTool',
    debug=False,
    bootloader_ignore_signals=False,
    strip=False,
    upx=True,
    console=False,
    disable_windowed_traceback=False,
    argv_emulation=False,
    target_arch=None,
    codesign_identity=None,
    entitlements_file=None,
)
coll = COLLECT(
    exe,
    a.binaries,
    a.datas,
    strip=False,
    upx=True,
    upx_exclude=[],
    name='LifelikeCoreMassTool',
)
