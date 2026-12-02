"""Render an original tabletop still life with Blender's CPU renderer."""

import math
import sys

import bpy
from mathutils import Vector


def point_at(obj, target):
    obj.rotation_euler = (Vector(target) - obj.location).to_track_quat("-Z", "Y").to_euler()


def material(name, color, metallic=0.0):
    mat = bpy.data.materials.new(name)
    mat.diffuse_color = (*color, 1)
    mat.use_nodes = True
    shader = mat.node_tree.nodes.get("Principled BSDF")
    shader.inputs["Base Color"].default_value = (*color, 1)
    shader.inputs["Metallic"].default_value = metallic
    return mat


bpy.ops.wm.read_factory_settings(use_empty=True)
bpy.ops.mesh.primitive_plane_add(size=200)
bpy.context.object.data.materials.append(material("Slate", (0.07, 0.17, 0.15)))
bpy.ops.mesh.primitive_cylinder_add(vertices=96, radius=1.6, depth=0.36, location=(0, 0, 0.18))
stand = bpy.context.object
stand.data.materials.append(material("Terracotta", (0.71, 0.21, 0.08)))
bevel = stand.modifiers.new("Rounded edge", "BEVEL")
bevel.width, bevel.segments = 0.08, 6
stand.modifiers.new("Normals", "WEIGHTED_NORMAL")
bpy.ops.mesh.primitive_torus_add(major_segments=96, minor_segments=40, location=(0, 0, 1.52))
ring = bpy.context.object
ring.rotation_euler = (math.radians(66), 0.0, math.radians(-25))
ring.data.materials.append(material("Mint enamel", (0.19, 0.72, 0.52), 0.25))
bpy.ops.object.shade_smooth()
bpy.ops.mesh.primitive_ico_sphere_add(subdivisions=2, radius=0.46, location=(0, 0, 1.52))
bpy.context.object.data.materials.append(material("Amber", (0.99, 0.54, 0.09), 0.12))
for location, energy, size in [((2, -4, 6), 1000, 4), ((-4, 1, 4), 750, 3)]:
    bpy.ops.object.light_add(type="AREA", location=location)
    light = bpy.context.object
    light.data.energy, light.data.shape, light.data.size = energy, "DISK", size
    point_at(light, (0, 0, 1))
bpy.ops.object.camera_add(location=(4.1, -6, 3.6))
camera = bpy.context.object
point_at(camera, (0, 0, 1.35))
scene = bpy.context.scene
scene.camera = camera
scene.render.engine = "CYCLES"
scene.cycles.device = "CPU"
scene.cycles.samples = 12
scene.cycles.use_denoising = False
scene.render.resolution_x, scene.render.resolution_y = 640, 480
scene.render.resolution_percentage = 100
scene.render.image_settings.file_format = "PNG"
scene.render.filepath = sys.argv[sys.argv.index("--") + 1]
bpy.ops.render.render(write_still=True)
