package queries

// This file previously held transactional hash-deletion query constants
// (GetHashIDsByHashlistIDQuery, DeleteHashlistAssociationsQuery,
// CheckHashAssociationExistsQuery, DeleteHashByIDQuery) backing the retired
// DeleteHashlistAssociationsTx helper family. Those helpers had no production
// callers and their junction DELETE did not maintain hashes.ref_count; the
// ref_count-driven deletion now lives in
// repository.HashListRepository.DeleteWithProgressStreaming.
