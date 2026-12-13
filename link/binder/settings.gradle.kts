pluginManagement {
    repositories { mavenCentral(); google(); gradlePluginPortal() }
}
dependencyResolutionManagement { repositories { mavenCentral(); google() } }
rootProject.name = "rutis-binder"
include(":library", ":client", ":server", ":denied")

val sdk = providers.gradleProperty("rutisSdk").orElse(providers.environmentVariable("RUTIS_SDK"))
if (sdk.isPresent) includeBuild(file(sdk.get()).resolve("kotlin/rutis"))
