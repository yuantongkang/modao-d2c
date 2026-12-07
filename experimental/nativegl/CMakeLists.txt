cmake_minimum_required(VERSION 3.21)
project(modao_native_gl LANGUAGES C)

if(NOT WIN32)
  message(FATAL_ERROR "This build target is for Windows; use the existing macOS framework build on macOS.")
endif()

set(NODE_INCLUDE_DIR "" CACHE PATH "Node.js include directory containing node_api.h")
set(NODE_IMPORT_LIBRARY "" CACHE FILEPATH "Node.js import library for the target architecture")
set(ANGLE_INCLUDE_DIR "" CACHE PATH "ANGLE include directory containing EGL and GLES3")
set(ANGLE_EGL_LIBRARY "" CACHE FILEPATH "ANGLE EGL import library")
set(ANGLE_GLES_LIBRARY "" CACHE FILEPATH "ANGLE GLESv2 import library")
set(ANGLE_RUNTIME_DIR "" CACHE PATH "Directory containing libEGL.dll and libGLESv2.dll from the matching ANGLE build")

foreach(input_path IN ITEMS "${NODE_INCLUDE_DIR}/node_api.h" "${NODE_IMPORT_LIBRARY}"
    "${ANGLE_INCLUDE_DIR}/EGL/eglext_angle.h" "${ANGLE_INCLUDE_DIR}/GLES3/gl3.h"
    "${ANGLE_EGL_LIBRARY}" "${ANGLE_GLES_LIBRARY}"
    "${ANGLE_RUNTIME_DIR}/libEGL.dll" "${ANGLE_RUNTIME_DIR}/libGLESv2.dll")
  if(NOT IS_ABSOLUTE "${input_path}" OR NOT EXISTS "${input_path}")
    message(FATAL_ERROR "Missing an absolute SDK input path: '${input_path}'")
  endif()
endforeach()

add_library(modao_gl MODULE modao_gl.c)
target_compile_features(modao_gl PRIVATE c_std_11)
target_compile_definitions(modao_gl PRIVATE NODE_GYP_MODULE_NAME=modao_gl)
target_include_directories(modao_gl PRIVATE "${NODE_INCLUDE_DIR}" "${ANGLE_INCLUDE_DIR}")
target_link_libraries(modao_gl PRIVATE "${NODE_IMPORT_LIBRARY}" "${ANGLE_EGL_LIBRARY}"
  "${ANGLE_GLES_LIBRARY}" windowscodecs ole32 uuid)
set_target_properties(modao_gl PROPERTIES PREFIX "" SUFFIX ".node")
install(TARGETS modao_gl LIBRARY DESTINATION native-gl RUNTIME DESTINATION native-gl)
install(FILES render_worker.mjs "${ANGLE_RUNTIME_DIR}/libEGL.dll" "${ANGLE_RUNTIME_DIR}/libGLESv2.dll"
  DESTINATION native-gl)
